package netguard

import (
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

func TestIsUnsafeAddr_CoversSpecialUseAndTransitionRanges(t *testing.T) {
	unsafe := []string{
		"0.0.0.0",
		"0.1.2.3",
		"10.0.0.1",
		"100.64.0.1",
		"100.100.100.200",
		"127.0.0.1",
		"169.254.169.254",
		"172.16.0.1",
		"192.0.0.1",
		"192.0.2.1",
		"192.88.99.1",
		"192.168.1.1",
		"198.51.100.1",
		"203.0.113.1",
		"224.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"::",
		"::1",
		"::1%lo",
		"::127.0.0.1",
		"::ffff:127.0.0.1",
		"::ffff:100.64.0.1",
		"64:ff9b::127.0.0.1",
		"64:ff9b:1::10.0.0.1",
		"100::1",
		"2001::1",
		"2001:2::1",
		"2001:db8::1",
		"2002:7f00:1::1",
		"fc00::1",
		"fe80::1",
		"fe80::1%eth0",
		"fec0::1",
		"ff02::1",
	}
	for _, s := range unsafe {
		addr, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("ParseAddr(%q) failed: %v", s, err)
		}
		if !IsUnsafeAddr(addr) {
			t.Errorf("IsUnsafeAddr(%q) = false, want true", s)
		}
	}

	safe := []string{"93.184.216.34", "17.253.144.10", "2606:2800:220:1:248:1893:25c8:1946"}
	for _, s := range safe {
		addr := netip.MustParseAddr(s)
		if IsUnsafeAddr(addr) {
			t.Errorf("IsUnsafeAddr(%q) = true, want false", s)
		}
	}
	if !IsUnsafeIP(nil) || IsUnsafeIP(net.ParseIP("93.184.216.34")) {
		t.Fatal("IsUnsafeIP returned unexpected result")
	}
}

func TestParseSafeURL_BlocksBypassForms(t *testing.T) {
	bad := []string{
		"",
		"http://is1-ssl.mzstatic.com/art.jpg",
		"https://user:pass@is1-ssl.mzstatic.com/art.jpg",
		"https://localhost/art.jpg",
		"https://sub.localhost/art.jpg",
		"https://service.local/art.jpg",
		"https://metadata.internal/art.jpg",
		"https://[::1%25lo]/art.jpg",
		"https://[fe80::1%25eth0]/art.jpg",
		"https://2130706433/art.jpg",
		"https://0x7f000001/art.jpg",
		"https://0177.0.0.1/art.jpg",
		"https://127.1/art.jpg",
		"https://100.64.0.1/art.jpg",
		"https://[64:ff9b::127.0.0.1]/art.jpg",
		"https://is1-ssl.mzstatic.com/\u009bart.jpg",
		"https://is1-ssl.mzstatic.com/\u202eart.jpg",
		"http://127.0.0.1:8080/art.jpg",
	}
	for _, raw := range bad {
		if _, err := ParseSafeURL(raw, 2048, false); err == nil {
			t.Errorf("ParseSafeURL(%q, allowLoopback=false) = nil, want error", raw)
		}
	}

	if _, err := ParseSafeURL("https://is1-ssl.mzstatic.com/image/thumb/1/512x512bb.jpg", 2048, false); err != nil {
		t.Errorf("ParseSafeURL(Apple CDN) failed: %v", err)
	}
	if _, err := ParseSafeURL("http://127.0.0.1:8080/art.jpg", 2048, true); err != nil {
		t.Errorf("ParseSafeURL(loopback with allowLoopback=true) failed: %v", err)
	}
	if _, err := ParseSafeURL("http://[::1%25lo]:8080/art.jpg", 2048, true); err == nil {
		t.Error("ParseSafeURL(loopback zone ID) unexpectedly succeeded")
	}
}

func TestSafeDialControl_BlocksUnsafeTargets(t *testing.T) {
	strict := SafeDialControl(false)
	for _, addr := range []string{"127.0.0.1:80", "100.64.0.1:443", "0.1.2.3:80", "[::1%lo0]:80", "[64:ff9b::127.0.0.1]:443"} {
		if err := strict("tcp", addr, nil); err == nil {
			t.Errorf("SafeDialControl(false)(%q) = nil, want error", addr)
		}
	}
	if err := strict("tcp", "93.184.216.34:443", nil); err != nil {
		t.Errorf("SafeDialControl(false)(public) = %v, want nil", err)
	}

	withLoop := SafeDialControl(true)
	if err := withLoop("tcp", "127.0.0.1:8080", nil); err != nil {
		t.Errorf("SafeDialControl(true)(loopback) = %v, want nil", err)
	}
	if err := withLoop("tcp", "100.64.0.1:8080", nil); err == nil {
		t.Error("SafeDialControl(true)(100.64.0.1) = nil, want error")
	}
}

func TestIsUnsafeIP_InvalidSliceLength(t *testing.T) {
	for _, ip := range []net.IP{{}, {1, 2, 3}} {
		if !IsUnsafeIP(ip) {
			t.Errorf("IsUnsafeIP(%v) = false, want true", ip)
		}
	}
}

func TestIsNumericIPv4Label_AndNonCanonicalHost(t *testing.T) {
	cases := []struct {
		label string
		want  bool
	}{
		{"", false},
		{"0x", false},
		{"0X", false},
		{"0x1g", false},
		{"0x7F", true},
		{"0X7f000001", true},
		{"0x10000000000000000", false},
		{"127", true},
		{"0177", true},
		{"abc", false},
	}
	for _, tc := range cases {
		if got := isNumericIPv4Label(tc.label); got != tc.want {
			t.Errorf("isNumericIPv4Label(%q) = %v, want %v", tc.label, got, tc.want)
		}
	}

	if IsNonCanonicalIPv4Host("1.2.3.4.5") {
		t.Error("IsNonCanonicalIPv4Host(1.2.3.4.5) = true, want false")
	}
	if IsNonCanonicalIPv4Host("") {
		t.Error("IsNonCanonicalIPv4Host(\"\") = true, want false")
	}
	if IsNonCanonicalIPv4Host("1..2") {
		t.Error("IsNonCanonicalIPv4Host(1..2) = true, want false")
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for _, host := range []string{"localhost", "LOCALHOST.", "127.0.0.1", "::1"} {
		if !IsLoopbackHost(host) {
			t.Errorf("IsLoopbackHost(%q) = false, want true", host)
		}
	}
	for _, host := range []string{"::1%lo0", "example.com", "93.184.216.34"} {
		if IsLoopbackHost(host) {
			t.Errorf("IsLoopbackHost(%q) = true, want false", host)
		}
	}
}

func TestHasUnsafeControlRunes_InvalidUTF8(t *testing.T) {
	if !HasUnsafeControlRunes("\xff") {
		t.Error("HasUnsafeControlRunes(invalid UTF-8) = false, want true")
	}
}

func TestParseSafeURL_AdditionalEdgeCasesAndHelper(t *testing.T) {
	if _, err := ParseSafeURL("https://is1-ssl.mzstatic.com/art.jpg", 10, false); err == nil {
		t.Error("expected error when URL exceeds maxLen")
	}
	if _, err := ParseSafeURL("https://example.com/%zz", 2048, false); err == nil {
		t.Error("expected error for invalid URL escape")
	}
	if _, err := ParseSafeURL("https://:443/path", 2048, false); err == nil {
		t.Error("expected error for URL missing hostname")
	}
	if _, err := ParseSafeURL("ftp://is1-ssl.mzstatic.com/art.jpg", 2048, false); err == nil {
		t.Error("expected error for disallowed scheme ftp")
	}

	if !IsSafePublicHTTPSURL("https://is1-ssl.mzstatic.com/art.jpg", 2048, false) {
		t.Error("IsSafePublicHTTPSURL(public HTTPS) = false, want true")
	}
	if IsSafePublicHTTPSURL("http://127.0.0.1:8080/art.jpg", 2048, false) {
		t.Error("IsSafePublicHTTPSURL(loopback HTTP with allowLoopback=false) = true, want false")
	}
	if !IsSafePublicHTTPSURL("http://localhost:8080/art.jpg", 2048, true) {
		t.Error("IsSafePublicHTTPSURL(localhost HTTP with allowLoopback=true) = false, want true")
	}
}

func TestSafeDialControl_InvalidAddresses(t *testing.T) {
	ctrl := SafeDialControl(false)
	if err := ctrl("tcp", "not-a-host-port", nil); err == nil {
		t.Error("expected error for address without port")
	}
	if err := ctrl("tcp", "example.com:443", nil); err == nil {
		t.Error("expected error for unparseable non-IP host")
	}
}

func TestNewSafeDialContext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})

	strictDial := NewSafeDialContext(time.Second, false)
	if conn, dialErr := strictDial(t.Context(), "tcp", ln.Addr().String()); dialErr == nil {
		_ = conn.Close()
		t.Fatal("NewSafeDialContext(allowLoopback=false) allowed loopback dial")
	}

	loopbackDial := NewSafeDialContext(time.Second, true)
	conn, err := loopbackDial(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("NewSafeDialContext(allowLoopback=true) failed: %v", err)
	}
	_ = conn.Close()
}

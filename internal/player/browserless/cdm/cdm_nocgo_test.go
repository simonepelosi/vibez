//go:build !cgo || (!linux && !darwin && !windows)

package cdm

import "testing"

func TestCDM_NoCgoStubs(t *testing.T) {
	if _, err := New("/tmp/lib.so"); err != errNoCgo {
		t.Fatalf("New = %v, want %v", err, errNoCgo)
	}
	var c CDM
	if err := c.SetServerCertificate([]byte{1}); err != errNoCgo {
		t.Fatalf("SetServerCertificate = %v", err)
	}
	if _, _, err := c.GenerateChallenge(make([]byte, 16)); err != errNoCgo {
		t.Fatalf("GenerateChallenge = %v", err)
	}
	if err := c.UpdateSession("s", []byte{1}); err != errNoCgo {
		t.Fatalf("UpdateSession = %v", err)
	}
	if err := c.CloseSession("s"); err != errNoCgo {
		t.Fatalf("CloseSession = %v", err)
	}
	if _, err := c.Decrypt([]byte{1}, []byte{1}, []byte{1}); err != errNoCgo {
		t.Fatalf("Decrypt = %v", err)
	}
	if _, err := c.DecryptSubsamples([]byte{1}, []byte{1}, []byte{1}, nil); err != errNoCgo {
		t.Fatalf("DecryptSubsamples = %v", err)
	}
	if _, err := c.DecryptSubsamplesReuse(&DecryptScratch{}, []byte{1}, []byte{1}, []byte{1}, nil); err != errNoCgo {
		t.Fatalf("DecryptSubsamplesReuse = %v", err)
	}
	if _, err := c.DecryptBatch(&DecryptScratch{}, []byte{1}, nil); err != errNoCgo {
		t.Fatalf("DecryptBatch = %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close = %v, want nil", err)
	}
}

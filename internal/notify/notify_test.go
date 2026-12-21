package notify

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type fakeSubPlayer struct {
	ch chan player.State
}

func (f *fakeSubPlayer) Subscribe() <-chan player.State { return f.ch }

type stubSender struct {
	mu     sync.Mutex
	sent   []Notification
	closed bool
	notify chan struct{}
}

func newStubSender() *stubSender {
	return &stubSender{notify: make(chan struct{}, 16)}
}

func (s *stubSender) Send(_ context.Context, n Notification) error {
	s.mu.Lock()
	s.sent = append(s.sent, n)
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
	return nil
}

func (s *stubSender) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *stubSender) snapshot() []Notification {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Notification, len(s.sent))
	copy(out, s.sent)
	return out
}

func TestService_DeduplicatesPauseResumeAndCoalescesRapidSkips(t *testing.T) {
	p := &fakeSubPlayer{ch: make(chan player.State, 16)}
	sender := newStubSender()

	svc := Start(p, Options{
		IconPath:      "/tmp/vibez.png",
		CoalesceDelay: 40 * time.Millisecond,
		Sender:        sender,
	})

	// Paused initial state must not trigger a notification.
	p.ch <- player.State{
		PlayID:  1,
		Playing: false,
		Track:   &provider.Track{ID: "1", Title: "Song A", Artist: "Artist A", Album: "Album A"},
	}
	time.Sleep(80 * time.Millisecond)
	if got := len(sender.snapshot()); got != 0 {
		t.Fatalf("expected 0 notifications while paused, got %d", got)
	}

	// Starting playback sends one notification; pause+resume of the same PlayID must NOT re-notify.
	p.ch <- player.State{
		PlayID:  1,
		Playing: true,
		Track:   &provider.Track{ID: "1", Title: "Song A\x1b[31m", Artist: "Artist A", Album: "Album A"},
	}
	select {
	case <-sender.notify:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first notification")
	}

	p.ch <- player.State{
		PlayID:  1,
		Playing: false,
		Track:   &provider.Track{ID: "1", Title: "Song A", Artist: "Artist A", Album: "Album A"},
	}
	p.ch <- player.State{
		PlayID:  1,
		Playing: true,
		Track:   &provider.Track{ID: "1", Title: "Song A", Artist: "Artist A", Album: "Album A"},
	}
	time.Sleep(80 * time.Millisecond)
	if got := len(sender.snapshot()); got != 1 {
		t.Fatalf("pause/resume of same PlayID triggered duplicate notification: got %d, want 1", got)
	}

	// Repeating the same track with a new PlayID DOES notify.
	p.ch <- player.State{
		PlayID:  2,
		Playing: true,
		Track:   &provider.Track{ID: "1", Title: "Song A", Artist: "Artist A", Album: "Album A"},
	}
	select {
	case <-sender.notify:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for repeat PlayID notification")
	}

	// Rapid skipping across 3 tracks within CoalesceDelay should emit only the final landed track.
	p.ch <- player.State{PlayID: 3, Playing: true, Track: &provider.Track{ID: "2", Title: "Skip 1", Artist: "X"}}
	p.ch <- player.State{PlayID: 4, Playing: true, Track: &provider.Track{ID: "3", Title: "Skip 2", Artist: "Y"}}
	p.ch <- player.State{PlayID: 5, Playing: true, Track: &provider.Track{ID: "4", Title: "Final Track", Artist: "Final Artist"}}
	select {
	case <-sender.notify:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for coalesced skip notification")
	}
	time.Sleep(80 * time.Millisecond)

	sent := sender.snapshot()
	if len(sent) != 3 {
		t.Fatalf("got %d notifications, want 3: %+v", len(sent), sent)
	}
	if sent[0].Title != "Song A" || sent[0].Body != "Artist A — Album A" || sent[0].IconPath != "/tmp/vibez.png" {
		t.Errorf("first notification not sanitized/formatted properly: %+v", sent[0])
	}
	if sent[2].Title != "Final Track" || sent[2].Body != "Final Artist" {
		t.Errorf("coalesced notification = %+v, want Final Track / Final Artist", sent[2])
	}

	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	sender.mu.Lock()
	closed := sender.closed
	sender.mu.Unlock()
	if !closed {
		t.Error("expected Close() to close underlying Sender")
	}
}

func TestBuildNotification_TruncatesAndSanitizes(t *testing.T) {
	longTitle := strings.Repeat("a", 200)
	n := buildNotification(provider.Track{
		Title:  longTitle + "\x1b[2J\u202eevil",
		Artist: "Radiohead",
		Album:  "In Rainbows",
	}, "")
	if len([]rune(n.Title)) > maxTitleRunes {
		t.Errorf("title rune count = %d, want <= %d", len([]rune(n.Title)), maxTitleRunes)
	}
	if strings.Contains(n.Title, "\x1b") || strings.ContainsRune(n.Title, '\u202e') {
		t.Errorf("title retained unsafe control/BiDi runes: %q", n.Title)
	}
	if n.Body != "Radiohead — In Rainbows" {
		t.Errorf("body = %q, want %q", n.Body, "Radiohead — In Rainbows")
	}
}

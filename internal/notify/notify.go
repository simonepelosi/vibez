package notify

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

const (
	defaultCoalesceDelay = 300 * time.Millisecond
	defaultSendTimeout   = 4 * time.Second
	maxTitleRunes        = 120
	maxBodyRunes         = 180
)

// Notification is a sanitized track-change toast ready for platform delivery.
type Notification struct {
	Title    string
	Body     string
	IconPath string
}

// Sender delivers a Notification to the host OS desktop notification daemon.
type Sender interface {
	Send(ctx context.Context, n Notification) error
	Close() error
}

// Options configures a track-change notification Service.
type Options struct {
	IconPath      string
	CoalesceDelay time.Duration
	SendTimeout   time.Duration
	Sender        Sender
	Log           func(string)
}

// Service subscribes to playback state transitions and emits debounced,
// sanitized desktop notifications whenever a new track begins playing.
type Service struct {
	sender   Sender
	iconPath string
	coalesce time.Duration
	timeout  time.Duration
	logFn    func(string)

	ctx       context.Context
	cancel    context.CancelFunc
	sub       <-chan player.State
	wg        sync.WaitGroup
	closeOnce sync.Once
}

// Start creates and starts a track-change notification Service subscribed to p.
func Start(p interface{ Subscribe() <-chan player.State }, opts Options) *Service {
	sender := opts.Sender
	if sender == nil {
		sender = newPlatformSender()
	}
	coalesce := opts.CoalesceDelay
	if coalesce < 0 {
		coalesce = 0
	} else if coalesce == 0 {
		coalesce = defaultCoalesceDelay
	}
	timeout := opts.SendTimeout
	if timeout <= 0 {
		timeout = defaultSendTimeout
	}

	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // G118: cancel stored in s.cancel and invoked by Close()
	s := &Service{
		sender:   sender,
		iconPath: opts.IconPath,
		coalesce: coalesce,
		timeout:  timeout,
		logFn:    opts.Log,
		ctx:      ctx,
		cancel:   cancel,
		sub:      p.Subscribe(),
	}
	s.wg.Add(1)
	go s.run()
	return s
}

// Close stops the notification loop, cancels any in-flight send, and closes
// the underlying OS notification sender.
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		s.cancel()
		s.wg.Wait()
		if s.sender != nil {
			closeErr = s.sender.Close()
		}
	})
	return closeErr
}

func (s *Service) run() {
	defer s.wg.Done()

	var (
		lastKey string
		pending *Notification
		timer   *time.Timer
		timerCh <-chan time.Time
	)
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerCh = nil
		}
	}
	defer stopTimer()

	deliver := func(n Notification) {
		sendCtx, cancel := context.WithTimeout(s.ctx, s.timeout)
		defer cancel()
		if err := s.sender.Send(sendCtx, n); err != nil && s.ctx.Err() == nil && s.logFn != nil {
			s.logFn(fmt.Sprintf("[notify] %s", provider.Clean(err.Error())))
		}
	}

	for {
		select {
		case <-s.ctx.Done():
			return
		case st, ok := <-s.sub:
			if !ok {
				return
			}
			if !st.Playing || st.Track == nil {
				continue
			}
			key := trackNotifyKey(st)
			if key == "" || key == lastKey {
				continue
			}
			lastKey = key

			n := buildNotification(*st.Track, s.iconPath)
			if n.Title == "" {
				continue
			}
			if s.coalesce <= 0 {
				deliver(n)
				continue
			}
			nCopy := n
			pending = &nCopy
			if timer == nil {
				timer = time.NewTimer(s.coalesce)
				timerCh = timer.C
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(s.coalesce)
			}
		case <-timerCh:
			timer = nil
			timerCh = nil
			if pending != nil {
				n := *pending
				pending = nil
				deliver(n)
			}
		}
	}
}

func trackNotifyKey(st player.State) string {
	if st.Track == nil {
		return ""
	}
	if st.PlayID > 0 {
		return fmt.Sprintf("play:%d:%s", st.PlayID, st.Track.ID)
	}
	id := st.Track.ID
	if id == "" {
		id = st.Track.CatalogID
	}
	return id + "\x00" + st.Track.Title + "\x00" + st.Track.Artist
}

func buildNotification(t provider.Track, iconPath string) Notification {
	title := truncateRunes(strings.TrimSpace(provider.Clean(t.Title)), maxTitleRunes)
	artist := strings.TrimSpace(provider.Clean(t.Artist))
	album := strings.TrimSpace(provider.Clean(t.Album))

	var body string
	switch {
	case artist != "" && album != "":
		body = artist + " — " + album
	case artist != "":
		body = artist
	default:
		body = album
	}
	body = truncateRunes(body, maxBodyRunes)

	return Notification{
		Title:    title,
		Body:     body,
		IconPath: iconPath,
	}
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 || utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	runes := []rune(s)
	if maxLen == 1 {
		return "…"
	}
	return string(runes[:maxLen-1]) + "…"
}

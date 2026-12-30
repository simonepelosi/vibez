package discord

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
)

// DefaultClientID is the registered Discord Application ID for vibez.
const DefaultClientID = "1553056382482129088"

// reconnectCooldown is the time to wait before retrying to connect after a failure.
const reconnectCooldown = 15 * time.Second

var dialIPC = DialIPC

// Service maintains the Discord Rich Presence session.
type Service struct {
	clientID string
	client   *IPCClient
	logMu    sync.RWMutex
	logger   func(string)
	mu       sync.Mutex

	nonceCounter atomic.Uint64
	lastTrackID  string
	lastPlaying  bool
	lastStart    int64
	lastConnErr  time.Time
	closed       bool
}

// NewService creates a Discord Rich Presence service.
func NewService(clientID string) *Service {
	if clientID == "" {
		clientID = DefaultClientID
	}
	return &Service{
		clientID: clientID,
	}
}

// SetLogger registers a logging callback.
func (s *Service) SetLogger(fn func(string)) {
	s.logMu.Lock()
	s.logger = fn
	s.logMu.Unlock()
}

func (s *Service) log(msg string) {
	s.logMu.RLock()
	fn := s.logger
	s.logMu.RUnlock()
	if fn != nil {
		fn("[discord] " + msg)
	}
}

type setActivityArgs struct {
	Pid      int       `json:"pid"`
	Activity *Activity `json:"activity"`
}

type setActivityCmd struct {
	Cmd   string          `json:"cmd"`
	Args  setActivityArgs `json:"args"`
	Nonce string          `json:"nonce"`
}

// Update updates the Rich Presence based on the player's current state.
func (s *Service) Update(st player.State) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return
	}

	trackID := ""
	if st.Track != nil {
		trackID = st.Track.ID
	}

	act := BuildActivity(st)

	var currentStart int64
	if act != nil && act.Timestamps != nil {
		currentStart = act.Timestamps.Start
	}

	drift := currentStart - s.lastStart
	if drift < 0 {
		drift = -drift
	}

	// Avoid re-sending identical presence if track and playing status haven't changed
	// and timestamp hasn't drifted (e.g. from seek or repeat-one loop).
	if trackID == s.lastTrackID && st.Playing == s.lastPlaying && drift <= 2 && s.client != nil {
		return
	}

	// Ensure connection
	if err := s.ensureConnected(); err != nil {
		return
	}

	nonce := fmt.Sprintf("%d", s.nonceCounter.Add(1))
	cmd := setActivityCmd{
		Cmd: "SET_ACTIVITY",
		Args: setActivityArgs{
			Pid:      os.Getpid(),
			Activity: act,
		},
		Nonce: nonce,
	}

	payload, err := jsonMarshal(cmd)
	if err != nil {
		s.log(fmt.Sprintf("marshal error: %v", err))
		return
	}

	if err := s.client.WriteFrame(OpFrame, payload); err != nil {
		s.log(fmt.Sprintf("write error: %v", err))
		_ = s.client.Close()
		s.client = nil
		s.lastConnErr = time.Now()
		return
	}

	s.lastTrackID = trackID
	s.lastPlaying = st.Playing
	s.lastStart = currentStart

	if act != nil {
		s.log(fmt.Sprintf("presence updated: %s — %s (%s)", act.State, act.Details, act.Assets.SmallText))
	} else {
		s.log("presence cleared")
	}
}

// ensureConnected verifies or establishes an IPC connection to Discord.
// Must be called with s.mu held.
func (s *Service) ensureConnected() error {
	if s.client != nil {
		return nil
	}

	if time.Since(s.lastConnErr) < reconnectCooldown {
		return ErrClosed
	}

	ipc, err := dialIPC()
	if err != nil {
		s.lastConnErr = time.Now()
		return err
	}

	if err := ipc.Handshake(s.clientID); err != nil {
		_ = ipc.Close()
		s.lastConnErr = time.Now()
		s.log(fmt.Sprintf("handshake failed: %v", err))
		return err
	}

	ipc.SetOnFrame(func(op uint32, payload []byte) {
		if op != OpFrame {
			return
		}
		var resp struct {
			Cmd  string `json:"cmd"`
			Evt  string `json:"evt"`
			Data struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"data"`
		}
		if err := json.Unmarshal(payload, &resp); err == nil {
			if resp.Evt == "ERROR" {
				s.log(fmt.Sprintf("%s error (%d): %s", sanitizeIPCPreview([]byte(resp.Cmd)), resp.Data.Code, sanitizeIPCPreview([]byte(resp.Data.Message))))
			}
		}
	})

	s.client = ipc
	s.log("connected to Discord IPC")
	return nil
}

// Close closes the Discord IPC connection.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.closed = true
	if s.client != nil {
		// Attempt to clear activity before disconnecting
		nonce := fmt.Sprintf("%d", s.nonceCounter.Add(1))
		cmd := setActivityCmd{
			Cmd: "SET_ACTIVITY",
			Args: setActivityArgs{
				Pid:      os.Getpid(),
				Activity: nil,
			},
			Nonce: nonce,
		}
		if payload, err := json.Marshal(cmd); err == nil {
			_ = s.client.WriteFrame(OpFrame, payload)
		}
		err := s.client.Close()
		s.client = nil
		return err
	}
	return nil
}

// Start launches a goroutine watching player state updates and synchronizing with Discord.
func Start(clientID string, p interface{ Subscribe() <-chan player.State }, log func(string)) *Service {
	s := NewService(clientID)
	if log != nil {
		s.SetLogger(log)
	}
	go func() {
		for st := range p.Subscribe() {
			s.Update(st)
		}
		_ = s.Close()
	}()
	return s
}

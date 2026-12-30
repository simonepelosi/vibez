//go:build windows

package cmd

import (
	"os"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type hangupQuitProgram struct {
	quitCh chan struct{}
}

func (p *hangupQuitProgram) Run() (tea.Model, error) { return nil, nil }
func (p *hangupQuitProgram) Send(tea.Msg)            {}
func (p *hangupQuitProgram) Quit() {
	select {
	case p.quitCh <- struct{}{}:
	default:
	}
}

func TestHangupQuitsCleanlyWindows(t *testing.T) {
	orig := notifyHangup
	t.Cleanup(func() { notifyHangup = orig })

	sigCh := make(chan chan<- os.Signal, 1)
	notifyHangup = func(ch chan<- os.Signal) {
		orig(ch)
		sigCh <- ch
	}

	prog := &hangupQuitProgram{quitCh: make(chan struct{}, 1)}
	stop := quitOnHangup(prog)
	defer stop()

	ch := <-sigCh
	ch <- syscall.SIGHUP
	select {
	case <-prog.quitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("SIGHUP did not call prog.Quit()")
	}
}

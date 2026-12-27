//go:build !windows

package cmd

import (
	"io"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type idleModel struct{ ready chan struct{} }

func (m idleModel) Init() tea.Cmd                       { close(m.ready); return nil }
func (m idleModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return m, nil }
func (m idleModel) View() tea.View                      { return tea.NewView("") }

func TestHangupQuitsCleanly(t *testing.T) {
	m := idleModel{ready: make(chan struct{})}
	prog := tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard))
	stop := quitOnHangup(prog)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		_, err := prog.Run()
		errCh <- err
	}()
	<-m.ready
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("Run = %v, want a clean quit", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SIGHUP did not stop the program")
	}
}

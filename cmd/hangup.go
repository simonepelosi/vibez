package cmd

import (
	"os"
	"os/signal"
	"syscall"
)

// quitOnHangup makes a closed terminal window quit prog cleanly, so the queue
// is still saved. Bubble Tea handles SIGINT and SIGTERM itself.
func quitOnHangup(prog teaProgram) (stop func()) {
	ch := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(ch, syscall.SIGHUP)
	go func() {
		select {
		case <-ch:
			prog.Quit()
		case <-done:
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

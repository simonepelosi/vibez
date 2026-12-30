package cmd

import (
	"os"
	"os/signal"
	"syscall"
)

var notifyHangup = func(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGHUP)
}

// quitOnHangup makes a closed terminal window quit prog cleanly, so the queue
// is still saved. Bubble Tea handles SIGINT and SIGTERM itself.
func quitOnHangup(prog teaProgram) (stop func()) {
	ch := make(chan os.Signal, 1)
	done := make(chan struct{})
	notifyHangup(ch)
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

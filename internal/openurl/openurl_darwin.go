//go:build darwin

package openurl

import "os/exec"

var (
	execCommand = exec.Command
	waitCmd     = func(cmd *exec.Cmd) { _ = cmd.Wait() }
)

func Open(rawURL string) error {
	if err := validateURL(rawURL); err != nil {
		return err
	}
	cmd := execCommand("open", "--", rawURL)
	if err := cmd.Start(); err != nil {
		return err
	}
	go waitCmd(cmd)
	return nil
}

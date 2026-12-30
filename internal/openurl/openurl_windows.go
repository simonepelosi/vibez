//go:build windows

package openurl

import "golang.org/x/sys/windows"

var (
	utf16PtrFromString = windows.UTF16PtrFromString
	shellExecute       = windows.ShellExecute
)

// Open delegates directly to the Windows URL association, without a command
// shell interpreting query strings or other URL characters.
func Open(rawURL string) error {
	if err := validateURL(rawURL); err != nil {
		return err
	}
	verb, err := utf16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := utf16PtrFromString(rawURL)
	if err != nil {
		return err
	}
	return shellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
}

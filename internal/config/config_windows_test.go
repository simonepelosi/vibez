//go:build windows

package config

import "testing"

func TestEnsurePrivatePermissionsWindows(t *testing.T) {
	ensurePrivatePermissions(`C:\vibez\config.json`)
}

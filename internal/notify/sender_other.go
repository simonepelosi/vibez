//go:build !linux && !darwin && !windows

package notify

import "context"

type noopSender struct{}

func newPlatformSender() Sender                             { return noopSender{} }
func (noopSender) Send(context.Context, Notification) error { return nil }
func (noopSender) Close() error                             { return nil }

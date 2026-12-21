//go:build !darwin

package vibe

import "context"

func resolveAppleFMHelper(_ context.Context, _ bool) (string, error) {
	return "", errAppleFMUnsupported
}

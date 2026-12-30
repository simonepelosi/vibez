package views

import (
	"testing"

	"charm.land/bubbles/v2/list"
)

func TestApplyListTheme_SkipsNilLists(t *testing.T) {
	l := list.New(nil, list.NewDefaultDelegate(), 0, 0)
	sig := applyListTheme(nil, &l, nil)
	if sig != currentListThemeSig() {
		t.Fatalf("applyListTheme signature mismatch: got %+v, want %+v", sig, currentListThemeSig())
	}
}

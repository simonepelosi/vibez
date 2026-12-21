//go:build linux

package notify

import "testing"

func TestFormatFreedesktopBody_ConditionalMarkupEscaping(t *testing.T) {
	in := "Simon & Garfunkel — <Bridge>"
	if got := formatFreedesktopBody(in, true); got != "Simon &amp; Garfunkel — &lt;Bridge&gt;" {
		t.Errorf("formatFreedesktopBody(markup=true) = %q, want HTML-escaped", got)
	}
	if got := formatFreedesktopBody(in, false); got != in {
		t.Errorf("formatFreedesktopBody(markup=false) = %q, want unescaped %q", got, in)
	}
}

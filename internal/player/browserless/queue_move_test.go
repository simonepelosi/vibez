//go:build linux || darwin || windows

package browserless

import (
	"slices"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
)

// The TUI edits its own copy of the queue and sends the same indices, so a
// moved track must end up exactly at to, and the playing track must keep
// playing.
func TestMoveInQueue_LandsAtDestination(t *testing.T) {
	ids := []string{"a", "b", "c", "d"}
	for from := range ids {
		for to := range ids {
			for playing := range ids {
				p := &Player{idx: playing}
				for _, id := range ids {
					p.queue = append(p.queue, provider.Track{ID: id})
				}
				want := slices.Delete(slices.Clone(ids), from, from+1)
				want = slices.Insert(want, to, ids[from])

				if err := p.MoveInQueue(from, to); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, tr := range p.Queue() {
					got = append(got, tr.ID)
				}
				if !slices.Equal(got, want) {
					t.Errorf("move %d to %d: queue = %v, want %v", from, to, got, want)
				}
				if got[p.idx] != ids[playing] {
					t.Errorf("move %d to %d: playing = %s, want %s", from, to, got[p.idx], ids[playing])
				}
			}
		}
	}
}

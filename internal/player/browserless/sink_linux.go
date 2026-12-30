//go:build linux

package browserless

import "github.com/simone-vibes/vibez/internal/player/gst"

var (
	ensureLinuxAACDecoder = gst.EnsureAACDecoder
	newLinuxGST           = gst.New
)

func newAudioSink() (audioSink, error) {
	if err := ensureLinuxAACDecoder(); err != nil {
		return nil, err
	}
	return newLinuxGST()
}

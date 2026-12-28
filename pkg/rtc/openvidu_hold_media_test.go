// BEGIN OPENVIDU BLOCK
package rtc

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/codecs/mime"
	"github.com/livekit/protocol/livekit"

	"github.com/livekit/livekit-server/pkg/rtc/types"
)

// holdableTrack stands for an *sfu.DownTrack: it can be held until it is bound
type holdableTrack struct {
	*webrtc.TrackLocalStaticRTP

	bound       atomic.Bool
	held        atomic.Bool
	boundUnheld atomic.Bool
	numHolds    atomic.Int32
}

func (h *holdableTrack) Bind(ctx webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	h.boundUnheld.Store(!h.held.Load())
	h.bound.Store(true)
	return h.TrackLocalStaticRTP.Bind(ctx)
}

func (h *holdableTrack) OpenViduHoldMedia() bool {
	if h.bound.Load() {
		return false
	}
	h.numHolds.Add(1)
	h.held.Store(true)
	return true
}

func (h *holdableTrack) OpenViduReleaseMedia() { h.held.Store(false) }

// newHoldMediaHarness is a client of the given browser that publishes audio and
// has a video section of its own for the track that it subscribes to, whose
// answer has just been applied.
func newHoldMediaHarness(t *testing.T, browser string) (*mediaSectionsHarness, *holdableTrack) {
	h := newMediaSectionsHarness(t)
	h.server.params.ClientInfo = ClientInfo{ClientInfo: &livekit.ClientInfo{Browser: browser}}
	_, err := h.client.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	})
	require.NoError(t, err)
	h.negotiate(nil)

	static, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: mime.MimeTypeVP8.String(), ClockRate: 90000},
		"v1", "v1",
	)
	require.NoError(t, err)
	track := &holdableTrack{TrackLocalStaticRTP: static}
	_, transceiver, err := h.server.AddTrack(
		track,
		types.AddTrackParams{},
		[]*livekit.Codec{{Mime: mime.MimeTypeVP8.String()}},
		RTCPFeedbackConfig{},
	)
	require.NoError(t, err)
	h.server.Negotiate(true)
	h.waitForRequirements(1)
	require.False(t, track.held.Load(), "held before any answer has it")

	h.negotiate(nil)
	require.NotEmpty(t, transceiver.Mid())
	require.True(t, track.bound.Load())
	return h, track
}

// A track that an answer brings to Firefox is held before it is bound, an offer
// is requested right after that answer, and the offer lets the track send.
func TestOpenViduHoldMediaUntilNextOffer(t *testing.T) {
	h, track := newHoldMediaHarness(t, "Firefox")
	require.False(t, track.boundUnheld.Load(), "bound before it was held")
	require.True(t, track.held.Load(), "not held after the answer")

	h.waitForRequirements(2)
	_, requestedAudios, requestedVideos := h.requested()
	require.Zero(t, requestedAudios)
	require.Equal(t, uint32(1), requestedVideos, "a section requested along with the offer")

	h.negotiate(nil)
	require.False(t, track.held.Load(), "still held after the next offer")

	// and that is all: no more offers requested, nothing held again
	h.negotiate(nil)
	require.False(t, track.held.Load())
	require.Equal(t, int32(1), track.numHolds.Load())
	requirements, _, _ := h.requested()
	require.Equal(t, 2, requirements, "an offer requested with nothing held")
}

// The client restarts ICE also with an answer pending, so such an offer does not
// say that it has applied the answer.
func TestOpenViduHoldMediaNotReleasedByICERestart(t *testing.T) {
	h, track := newHoldMediaHarness(t, "Firefox")

	h.negotiate(&webrtc.OfferOptions{ICERestart: true})
	require.True(t, track.held.Load(), "released by an ICE restart")
	h.waitForRequirements(3)

	h.negotiate(nil)
	require.False(t, track.held.Load(), "still held after the next offer")
}

// A client that makes no other offer gets the media anyway.
func TestOpenViduHoldMediaTimeout(t *testing.T) {
	_, track := newHoldMediaHarness(t, "Firefox")
	require.True(t, track.held.Load())
	require.Eventually(t, func() bool {
		return !track.held.Load()
	}, openviduHoldMediaTimeout+5*time.Second, 50*time.Millisecond, "held for good")
}

// The other browsers get their media at once, with no other offer.
func TestOpenViduHoldMediaOnlyForFirefox(t *testing.T) {
	h, track := newHoldMediaHarness(t, "Chrome")
	require.True(t, track.boundUnheld.Load())
	h.negotiate(nil)
	require.Zero(t, track.numHolds.Load())
	requirements, _, _ := h.requested()
	require.Equal(t, 1, requirements, "an offer requested with nothing held")
}

// END OPENVIDU BLOCK

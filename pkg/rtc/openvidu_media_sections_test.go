// BEGIN OPENVIDU BLOCK
package rtc

import (
	"testing"
	"time"

	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"
)

// newMediaSectionsHarnessNegotiated is a client that publishes audio, with one
// offer answered.
func newMediaSectionsHarnessNegotiated(t *testing.T) *mediaSectionsHarness {
	h := newMediaSectionsHarness(t)
	_, err := h.client.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	})
	require.NoError(t, err)
	h.negotiate(nil)
	return h
}

// deliverOffer sends the client's current local offer, made earlier, and
// applies the answer.
func (h *mediaSectionsHarness) deliverOffer() {
	h.mu.Lock()
	answersBefore := h.answers
	h.offerID++
	offerID := h.offerID
	h.mu.Unlock()

	require.NoError(h.t, h.server.HandleRemoteDescription(*h.client.LocalDescription(), offerID))
	require.Eventually(h.t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.answers > answersBefore
	}, 5*time.Second, 10*time.Millisecond, "server did not produce answer")

	h.mu.Lock()
	answer := *h.answer
	h.mu.Unlock()
	require.NoError(h.t, h.client.SetRemoteDescription(answer))
}

func (h *mediaSectionsHarness) waitForRequirements(n int) {
	require.Eventually(h.t, func() bool {
		requirements, _, _ := h.requested()
		return requirements >= n
	}, 5*time.Second, 10*time.Millisecond, "server did not send the media sections requirement")
}

// An offer that the client made before the requirement for a new transceiver
// reached it arrives after the requirement. Upstream asked for the section again
// when it answered that offer, the client added two sections, and the next
// subscription of that kind went onto the spare one, which libwebrtc native
// clients before webrtc-sdk/webrtc#321 never report.
func TestOpenViduMediaSectionsNotRequestedTwiceForInFlightOffer(t *testing.T) {
	h := newMediaSectionsHarnessNegotiated(t)

	inFlight, err := h.client.CreateOffer(nil)
	require.NoError(t, err)
	require.NoError(t, h.client.SetLocalDescription(inFlight))

	_, v1 := h.addVideoTrack("v1")
	require.Empty(t, v1.Mid())
	h.server.Negotiate(true)
	h.waitForRequirements(1)

	h.deliverOffer()
	h.negotiate(nil)

	_, _, requestedVideos := h.requested()
	require.Equal(t, uint32(1), requestedVideos, "one transceiver, more than one video section requested")
	require.NotEmpty(t, v1.Mid(), "subscribed track never got a media section")
	require.Equal(t, 1, h.clientVideoTransceivers(), "the client added a spare video section")

	// the next subscription gets a section of its own
	_, v2 := h.addVideoTrack("v2")
	require.Empty(t, v2.Mid(), "the next subscription went onto a spare section")
	h.server.Negotiate(true)
	h.waitForRequirements(2)
	h.negotiate(nil)
	require.NotEmpty(t, v2.Mid())
	_, _, requestedVideos = h.requested()
	require.Equal(t, uint32(2), requestedVideos)
}

// A requirement that the client lost is sent again once the second offer after it
// still lacks the section, without an ICE restart.
func TestOpenViduMediaSectionsRequestedAgainWhenLost(t *testing.T) {
	h := newMediaSectionsHarnessNegotiated(t)

	_, v1 := h.addVideoTrack("v1")
	h.server.Negotiate(true)
	h.waitForRequirements(1)
	h.mu.Lock()
	h.pendingVideos = 0
	h.mu.Unlock()

	h.negotiate(nil) // may be an offer made before the requirement arrived
	_, _, requestedVideos := h.requested()
	require.Equal(t, uint32(1), requestedVideos, "requested again after a single offer")

	h.negotiate(nil) // the requirement was lost: asked for again
	_, _, requestedVideos = h.requested()
	require.Equal(t, uint32(2), requestedVideos, "lost requirement was never re-issued")

	h.negotiate(nil)
	require.NotEmpty(t, v1.Mid(), "subscribed track never got a media section")
}

// A transceiver that goes away before its section arrives leaves more sections
// requested than transceivers waiting. Nothing more is asked for, and the
// section that arrives settles the count.
func TestOpenViduMediaSectionsRequestedForRemovedTransceiver(t *testing.T) {
	h := newMediaSectionsHarnessNegotiated(t)

	sender, _ := h.addVideoTrack("v1")
	h.server.Negotiate(true)
	h.waitForRequirements(1)
	require.NoError(t, h.server.RemoveTrack(sender))

	h.server.Negotiate(true)
	h.waitForRequirements(2)
	_, requestedAudios, requestedVideos := h.requested()
	require.Equal(t, uint32(0), requestedAudios)
	require.Equal(t, uint32(1), requestedVideos, "asked for more sections than transceivers waiting")

	h.negotiate(nil)
	_, v2 := h.addVideoTrack("v2")
	h.server.Negotiate(true)
	h.waitForRequirements(3)
	h.negotiate(nil)
	h.negotiate(nil)
	require.NotEmpty(t, v2.Mid(), "subscribed track never got a media section")
}

// answerSection returns the direction of the media section mid of the last
// answer, and whether it has a msid.
func (h *mediaSectionsHarness) answerSection(mid string) (string, bool) {
	h.mu.Lock()
	answer := *h.answer
	h.mu.Unlock()
	parsed, err := answer.Unmarshal()
	require.NoError(h.t, err)
	for _, media := range parsed.MediaDescriptions {
		if m, _ := media.Attribute(sdp.AttrKeyMID); m != mid {
			continue
		}
		_, hasMsid := media.Attribute(sdp.AttrKeyMsid)
		for _, d := range []string{"sendrecv", "sendonly", "recvonly", "inactive"} {
			if _, ok := media.Attribute(d); ok {
				return d, hasMsid
			}
		}
		return "", hasMsid
	}
	require.Failf(h.t, "no media section in the answer", "mid %s", mid)
	return "", false
}

// A section that the client receives on and that no track is sent on is
// answered inactive, not sendonly without a msid, and the track that reuses it
// later makes it sendonly with a msid, as in a new section.
func TestOpenViduMediaSectionsUnusedAnsweredInactive(t *testing.T) {
	h := newMediaSectionsHarnessNegotiated(t)

	unused, err := h.client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	require.NoError(t, err)
	h.negotiate(nil)
	mid := unused.Mid()
	require.NotEmpty(t, mid)
	direction, hasMsid := h.answerSection(mid)
	require.Equal(t, "inactive", direction, "a section with nothing to send is not answered inactive")
	require.False(t, hasMsid)

	// the section the client publishes on is still answered recvonly
	for _, tr := range h.client.GetTransceivers() {
		if tr.Kind() == webrtc.RTPCodecTypeAudio {
			direction, _ = h.answerSection(tr.Mid())
			require.Equal(t, "recvonly", direction)
		}
	}

	_, v1 := h.addVideoTrack("v1")
	require.Equal(t, mid, v1.Mid(), "the unused section was not reused")
	h.server.Negotiate(true)
	h.negotiate(nil)
	direction, hasMsid = h.answerSection(mid)
	require.Equal(t, "sendonly", direction)
	require.True(t, hasMsid)
	_, requestedAudios, requestedVideos := h.requested()
	require.Zero(t, requestedAudios+requestedVideos, "a section was requested although an unused one was there")
}

// END OPENVIDU BLOCK

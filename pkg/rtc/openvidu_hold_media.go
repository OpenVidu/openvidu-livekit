// BEGIN OPENVIDU BLOCK
package rtc

import (
	"time"

	"github.com/pion/webrtc/v4"
)

// Holding the media of a new subscription until Firefox has the answer that brings it (single peer
// connection mode, where the client makes every offer).
//
// This side applies its answer before it sends it, and pion binds the new DownTracks then, so their
// first packets can reach the client before the answer does. Firefox is the only client known to break
// on it. It gives a packet with an SSRC it does not know to a media section by its payload type when that
// section is the only one receiving that payload type and has got no packet yet, whatever mid the packet
// carries (MediaPipelineFilter::Filter). In practice that is the video subscribed before this one, when
// its publisher has sent nothing yet. That section takes the SSRC, and when the answer gives the SSRC to
// its own section, Firefox creates the receive stream of the latter before it takes the SSRC from the
// former ("rtp_demuxer ... Unable to add sink ... due to conflicting criteria"). The new stream never
// gets a packet and is not set up again: the subscription stays without media.
//
// So the DownTracks that an answer binds do not send until the next offer of the client, which makes it
// only once it has applied the answer, and that offer is requested right after the answer
// (sendUnmatchedMediaRequirement). An offer that restarts ICE does not count: the client makes it even
// with an answer pending. The cost is one more offer and answer, and one round trip, per subscription.

// openviduHoldMediaTimeout is how long a DownTrack is held when the client makes no offer: better to
// risk the first packets than to send nothing.
const openviduHoldMediaTimeout = 5 * time.Second

// openviduMediaHolder is what the transport needs of an *sfu.DownTrack
type openviduMediaHolder interface {
	OpenViduHoldMedia() bool
	OpenViduReleaseMedia()
}

// openviduHoldMediaUntilNextOffer holds the DownTracks that the answer about to be applied binds. Called
// before the answer is set as the local description.
func (t *PCTransport) openviduHoldMediaUntilNextOffer() {
	if !t.params.ClientInfo.isFirefox() {
		return
	}

	var held []openviduMediaHolder
	var mids []string
	for _, tr := range t.pc.GetTransceivers() {
		sender := tr.Sender()
		if tr.Mid() == "" || sender == nil {
			continue
		}
		if holder, ok := sender.Track().(openviduMediaHolder); ok && holder.OpenViduHoldMedia() {
			held = append(held, holder)
			mids = append(mids, tr.Mid())
		}
	}
	if len(held) == 0 {
		return
	}
	t.params.Logger.Debugw("holding media until the next offer", "mids", mids)

	timer := time.AfterFunc(openviduHoldMediaTimeout, func() {
		if t.pc.ConnectionState() != webrtc.PeerConnectionStateClosed {
			t.params.Logger.Infow("no offer from the client after the answer, sending the media held", "mids", mids)
		}
		for _, holder := range held {
			holder.OpenViduReleaseMedia()
		}
	})

	t.lock.Lock()
	defer t.lock.Unlock()
	t.openviduHeldMedia = append(t.openviduHeldMedia, held...)
	t.openviduHeldMediaTimers = append(t.openviduHeldMediaTimers, timer)
}

// openviduReleaseHeldMedia lets the DownTracks held send. Called when an offer arrives.
func (t *PCTransport) openviduReleaseHeldMedia(offerRestartICE bool) {
	if offerRestartICE {
		return
	}

	t.lock.Lock()
	held, timers := t.openviduHeldMedia, t.openviduHeldMediaTimers
	t.openviduHeldMedia, t.openviduHeldMediaTimers = nil, nil
	t.lock.Unlock()

	for _, timer := range timers {
		timer.Stop()
	}
	for _, holder := range held {
		holder.OpenViduReleaseMedia()
	}
}

// openviduIsHoldingMedia returns whether a DownTrack waits for the client's next offer, which has to be
// requested then.
func (t *PCTransport) openviduIsHoldingMedia() bool {
	t.lock.RLock()
	defer t.lock.RUnlock()
	return len(t.openviduHeldMedia) != 0
}

// END OPENVIDU BLOCK

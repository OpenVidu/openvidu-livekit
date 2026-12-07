// BEGIN OPENVIDU BLOCK
package rtc

import (
	"strings"

	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// The media sections of a remote offerer (single peer connection mode) that the
// transport has nothing to send on yet: it asks for them without asking twice
// for one transceiver, and it answers them inactive.
//
// Upstream reset the count of sections requested to zero on every answer, as if
// the offer just answered had brought every section asked for so far. An offer
// that the client made before a request reached it lacks those sections, so the
// answer asked for them again, and the client added them twice. The spare
// section was then answered sendonly with no msid, and the next subscription of
// that kind went onto it. libwebrtc before webrtc-sdk/webrtc#321 (React Native
// and the other native clients built on it) fires no track event when only the
// msid of a section it already receives on changes, so that subscriber never got
// the track: no error, and the subscription stays pending
// (livekit/client-sdk-js#2194).
//
// numRequestSent{Audios,Videos} now count the sections requested that no offer
// has brought yet. An offer brings a requested section when it adds a section
// the client receives on. The client makes one offer at a time and makes it with
// every section requested so far, so a request is lost when the second offer
// after it still lacks the section; and an ICE restart offer, after a signal
// reconnection, counts as losing every request. Lost requests are asked for
// again.

// openviduTakeMediaSectionsFromOffer counts the sections that a remote offer
// brings. Called before the offer is set as the remote description.
func (t *PCTransport) openviduTakeMediaSectionsFromOffer(parsed *sdp.SessionDescription) {
	if parsed == nil {
		return
	}
	known := make(map[string]bool)
	for _, tr := range t.pc.GetTransceivers() {
		if mid := tr.Mid(); mid != "" {
			known[mid] = true
		}
	}
	var newAudios, newVideos uint32
	for _, media := range parsed.MediaDescriptions {
		if media.MediaName.Port.Value == 0 {
			continue
		}
		mid, _ := media.Attribute(sdp.AttrKeyMID)
		if mid == "" || known[mid] {
			continue
		}
		if _, sendonly := media.Attribute(webrtc.RTPTransceiverDirectionSendonly.String()); sendonly {
			continue
		}
		if _, inactive := media.Attribute(webrtc.RTPTransceiverDirectionInactive.String()); inactive {
			continue
		}
		switch strings.ToLower(media.MediaName.Media) {
		case "audio":
			newAudios++
		case "video":
			newVideos++
		}
	}
	_, restartICE, _ := t.isRemoteOfferRestartICE(parsed)

	t.lock.Lock()
	defer t.lock.Unlock()
	t.numRequestSentAudios -= min(t.numRequestSentAudios, newAudios)
	t.numRequestSentVideos -= min(t.numRequestSentVideos, newVideos)
	if t.numRequestSentAudios+t.numRequestSentVideos == 0 {
		return
	}
	t.openviduOffersSinceRequest++
	if restartICE || t.openviduOffersSinceRequest >= 2 {
		t.params.Logger.Debugw(
			"media sections requested and never offered, requesting them again",
			"numAudios", t.numRequestSentAudios,
			"numVideos", t.numRequestSentVideos,
			"restartICE", restartICE,
		)
		t.numRequestSentAudios, t.numRequestSentVideos = 0, 0
	}
}

// openviduUnrequestedMediaSections returns how many sections to ask for, and
// counts them as requested: the transceivers waiting for a section, counted now,
// less those already asked for.
func (t *PCTransport) openviduUnrequestedMediaSections() (uint32, uint32) {
	numUnmatchedAudios, numUnmatchedVideos := t.getNumUnmatchedTransceivers()

	t.lock.Lock()
	defer t.lock.Unlock()
	numAudios := numUnmatchedAudios - min(numUnmatchedAudios, t.numRequestSentAudios)
	numVideos := numUnmatchedVideos - min(numUnmatchedVideos, t.numRequestSentVideos)
	if numAudios+numVideos != 0 {
		t.numRequestSentAudios += numAudios
		t.numRequestSentVideos += numVideos
		t.openviduOffersSinceRequest = 0
	}
	return numAudios, numVideos
}

// openviduAnswerUnusedSectionsInactive returns the answer for the remote
// offerer with every audio and video section that has nothing to send, and that
// pion answers sendonly, answered inactive instead.
//
// A section that the client offers recvonly and that no track is sent on yet (a
// requested section that the subscription it was for no longer needs, or one of
// the sections livekit-client offers before any subscription) is answered
// sendonly with no msid and no ssrc. pion itself keeps such a transceiver as
// inactive (setRTPTransceiverCurrentDirection, so that AddTrack can reuse it),
// and JSEP answers inactive for a transceiver with nothing to send. The client,
// though, takes the section as receiving, and that breaks two kinds of clients:
//   - libwebrtc before webrtc-sdk/webrtc#321 (React Native and the other native
//     clients built on it) fires its track event when a section starts
//     receiving, so it fires none when the section is reused for a subscription
//     with a msid, and that subscription never gets its track;
//   - Firefox lets the receiver of that section learn the SSRC of the packets
//     it gets, and its receiver took the SSRC of the video of another section,
//     whose receive stream then lost its packets (two receive streams with one
//     SSRC: "rtp_demuxer ... would conflict with existing sink"), so that video
//     was never decoded.
//
// Answered inactive, the section receives nothing until a track is sent on it,
// and then it starts receiving, with a msid, as a new section does. pion needs
// its own answer as its local description, so only the copy sent to the client
// changes.
func (t *PCTransport) openviduAnswerUnusedSectionsInactive(sd webrtc.SessionDescription) webrtc.SessionDescription {
	parsed, err := sd.Unmarshal()
	if err != nil {
		t.params.Logger.Warnw("could not unmarshal answer to mark unused media sections inactive", err)
		return sd
	}
	var mids []string
	for _, media := range parsed.MediaDescriptions {
		if media.MediaName.Port.Value == 0 {
			continue
		}
		switch strings.ToLower(media.MediaName.Media) {
		case "audio", "video":
		default:
			continue
		}
		if _, ok := media.Attribute(sdp.AttrKeyMsid); ok {
			continue
		}
		if _, ok := media.Attribute(sdp.AttrKeySSRC); ok {
			continue
		}
		for i, attr := range media.Attributes {
			if attr.Key == sdp.AttrKeySendOnly {
				media.Attributes[i] = sdp.NewPropertyAttribute(sdp.AttrKeyInactive)
				mid, _ := media.Attribute(sdp.AttrKeyMID)
				mids = append(mids, mid)
			}
		}
	}
	if len(mids) == 0 {
		return sd
	}
	marshalled, err := parsed.Marshal()
	if err != nil {
		t.params.Logger.Warnw("could not marshal answer with unused media sections inactive", err)
		return sd
	}
	t.params.Logger.Debugw("media sections with nothing to send answered inactive", "mids", mids)
	return webrtc.SessionDescription{Type: sd.Type, SDP: string(marshalled)}
}

// END OPENVIDU BLOCK

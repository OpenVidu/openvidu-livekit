// BEGIN OPENVIDU BLOCK
package rtc

import (
	"slices"

	"github.com/pion/ice/v4"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"

	"github.com/livekit/protocol/logger"
)

// The candidates of a one-shot answer (WHIP: the answer to the offer, and the
// answer to an ICE restart) are listed by priority, highest first, so that the
// UDP host candidates come first.
//
// Pion lists them in no fixed order: pion/ice keeps the local candidates in a
// map by network type, and GetLocalCandidates walks that map, so every answer
// listed either its UDP or its TCP candidates first. A full ICE agent does not
// mind, since it tries the candidate pairs by priority (RFC 8445), but ffmpeg's
// WHIP client (libavformat/whip.c, in 8.1 and 9.1) takes the first host
// candidate of the answer and gives up when it is a TCP one ("Protocol tcp is
// not supported by RTC, choose udp"): with rtc.tcp_port set, an ffmpeg WHIP
// publisher that bypasses transcoding failed about one time in two.

// openviduCandidatesByPriority returns sd with the candidates of every media
// section, and of the session level, listed by priority, highest first.
// Candidates of the same priority keep their order, and every other attribute
// keeps its place: the candidates only swap places among themselves. sd is
// returned unchanged when its candidates are in that order already.
func openviduCandidatesByPriority(sd webrtc.SessionDescription, l logger.Logger) webrtc.SessionDescription {
	parsed, err := sd.Unmarshal()
	if err != nil {
		l.Warnw("could not unmarshal SDP to order candidates", err)
		return sd
	}

	moved := openviduOrderCandidatesByPriority(parsed.Attributes)
	for _, m := range parsed.MediaDescriptions {
		moved = openviduOrderCandidatesByPriority(m.Attributes) || moved
	}
	if !moved {
		return sd
	}

	bytes, err := parsed.Marshal()
	if err != nil {
		l.Warnw("could not marshal SDP to order candidates", err)
		return sd
	}
	sd.SDP = string(bytes)
	return sd
}

// openviduOrderCandidatesByPriority sorts the candidates among attrs, in the
// places they already take, and tells whether any of them moved. A candidate
// that cannot be parsed counts as the lowest priority.
func openviduOrderCandidatesByPriority(attrs []sdp.Attribute) bool {
	type candidate struct {
		attr     sdp.Attribute
		priority uint32
	}
	var places []int
	var candidates []candidate
	for i, a := range attrs {
		if !a.IsICECandidate() {
			continue
		}
		var priority uint32
		if c, err := ice.UnmarshalCandidate(a.Value); err == nil {
			priority = c.Priority()
		}
		places = append(places, i)
		candidates = append(candidates, candidate{attr: a, priority: priority})
	}

	sorted := slices.Clone(candidates)
	slices.SortStableFunc(sorted, func(a, b candidate) int {
		switch {
		case a.priority > b.priority:
			return -1
		case a.priority < b.priority:
			return 1
		default:
			return 0
		}
	})

	moved := false
	for i, place := range places {
		if sorted[i].attr != candidates[i].attr {
			moved = true
		}
		attrs[place] = sorted[i].attr
	}
	return moved
}

// END OPENVIDU BLOCK

// BEGIN OPENVIDU BLOCK
package sfu

import (
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// The MID header extension (sdes:mid) in the packets of a DownTrack.
//
// Every packet of a DownTrack (media, retransmission, padding, probe, blank
// frame: they all go through addDummyExtensions) carries the mid of its
// transceiver where sdes:mid is negotiated for sending, as RFC 8843 asks of an
// endpoint that negotiated it and as browsers and mediasoup do. LiveKit
// negotiates it for sending only in single peer connection mode (the
// subscriber direction of two peer connections does not register it), where
// the client makes every offer and the answer can leave m-sections sendonly
// without an SSRC: pion creates a sendonly transceiver for each m-section
// offered recvonly, and answers it so until a track is added. Without the mid
// in the packet, the receiver has only the SSRC and the payload type to tell
// the m-section of a packet, and the SSRC of a new subscription is signalled
// only by the answer that adds it. In CI run 47515099811, two receivers of
// Firefox for Android claimed the SSRC of a new subscription, the
// subscription's own and the receiver of one of those m-sections without an
// SSRC, which had learnt it from the packets; they recreated each other's
// streams endlessly and the video never decoded. With the mid in the packet,
// Firefox routes it by its mid before anything else.
type midExtension struct {
	id    uint8
	value []byte
}

// setMidExtension takes the id negotiated for sdes:mid and the mid of the
// transceiver, if it has one and it fits a one-byte header extension element
// (16 bytes)
func (d *DownTrack) setMidExtension(tr *webrtc.RTPTransceiver, id int) {
	if mid := tr.Mid(); mid != "" && len(mid) <= 16 {
		d.midExt.Store(&midExtension{id: uint8(id), value: []byte(mid)})
	}
}

func (d *DownTrack) addMidExtension(hdr *rtp.Header) {
	if midExt := d.midExt.Load(); midExt != nil {
		hdr.SetExtension(midExt.id, midExt.value)
	}
}

// END OPENVIDU BLOCK

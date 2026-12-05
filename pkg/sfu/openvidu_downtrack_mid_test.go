// BEGIN OPENVIDU BLOCK
package sfu_test

import (
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/stretchr/testify/require"

	"github.com/livekit/mediatransportutil/pkg/codec"
	"github.com/livekit/protocol/logger"

	"github.com/livekit/livekit-server/pkg/sfu/buffer"
	"github.com/livekit/livekit-server/pkg/sfu/pacer"
	"github.com/livekit/livekit-server/pkg/sfu/testutils"
	"github.com/livekit/livekit-server/pkg/testutils/vnettest"
)

// rtxHeaderPacer records a deep copy of the header of every RTX packet: the
// pacer recycles a header's extensions once the packet is sent
type rtxHeaderPacer struct {
	pacer.Pacer

	lock sync.Mutex
	rtx  []rtp.Header
}

func (c *rtxHeaderPacer) Enqueue(p *pacer.Packet) {
	if p.Header != nil && p.IsRTX {
		c.lock.Lock()
		c.rtx = append(c.rtx, p.Header.Clone())
		c.lock.Unlock()
	}
	c.Pacer.Enqueue(p)
}

func (c *rtxHeaderPacer) rtxHeaders() []rtp.Header {
	c.lock.Lock()
	defer c.lock.Unlock()
	return append([]rtp.Header(nil), c.rtx...)
}

// midExtensionID is the id negotiated for sdes:mid on the DownTrack's sender, 0 if none
func midExtensionID(dh *downTrackHarness) uint8 {
	for _, ext := range dh.dt.GetTransceiver().Sender().GetParameters().HeaderExtensions {
		if ext.URI == sdp.SDESMidURI {
			return uint8(ext.ID)
		}
	}
	return 0
}

func carriesMid(hdr *rtp.Header, id uint8, mid string) bool {
	return id != 0 && string(hdr.GetExtension(id)) == mid
}

// forwardVP8KeyFrame has the DownTrack forward a one-packet VP8 key frame
func forwardVP8KeyFrame(t *testing.T, dh *downTrackHarness, sn uint16, ts uint32) {
	t.Helper()
	ep, err := testutils.GetTestExtPacketVP8(&testutils.TestExtPacketParams{
		SequenceNumber: sn,
		Timestamp:      ts,
		SSRC:           0x33333333,
		PayloadType:    96,
		PayloadSize:    50,
		IsKeyFrame:     true,
		Marker:         true,
	}, &codec.VP8{FirstByte: 0x10, S: true, PictureID: sn & 0x7fff, IsKeyFrame: true})
	require.NoError(t, err)
	dh.dt.WriteRTP(ep, 0)
}

// Where sdes:mid is negotiated for sending (single peer connection mode), the
// packets of a DownTrack carry the mid of its transceiver: forwarded media,
// padding and retransmissions alike
func TestDownTrackSendsMidWhereNegotiated(t *testing.T) {
	h := vnettest.NewHosts(t)
	factory := buffer.NewFactoryOfBufferFactory(500, 500).CreateBufferFactory()
	cp := &rtxHeaderPacer{Pacer: pacer.NewPassThrough(logger.GetLogger(), newNullBWE())}
	t.Cleanup(cp.Stop)

	dh := newBoundDownTrack(t, h, factory, vp8CodecParams, cp, vnettest.MediaEngineConfig{Video: true, SimulcastExtensions: true})
	id := midExtensionID(dh)
	require.NotZero(t, id, "sdes:mid is not negotiated on the sender")
	mid := dh.dt.GetTransceiver().Mid()
	require.NotEmpty(t, mid)
	dh.dt.ForceForwardLayerForTest(buffer.VideoLayer{Spatial: 0, Temporal: 0})

	// The DownTrack reads the negotiated extensions in a goroutine when it binds,
	// so the first packets may go out before it has the mid
	sn := uint16(5000)
	ts := uint32(180000)
	require.Eventually(t, func() bool {
		forwardVP8KeyFrame(t, dh, sn, ts)
		sn++
		ts += 3000
		for _, pkt := range dh.capture.all() {
			if carriesMid(&pkt.Header, id, mid) {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "no forwarded media packet carries the mid %q", mid)

	// From then on every packet carries it: media and padding
	baseline := dh.capture.count()
	forwardVP8KeyFrame(t, dh, sn, ts)
	const numPadding = 3
	sent := 0
	require.Eventually(t, func() bool {
		if dh.dt.WritePaddingRTP(500, true, false) > 0 {
			sent++
		}
		return sent >= numPadding
	}, 5*time.Second, 20*time.Millisecond, "no padding written")
	require.Eventually(t, func() bool {
		return dh.capture.count() >= baseline+1+numPadding
	}, 10*time.Second, 20*time.Millisecond, "the media and padding packets did not arrive")
	for _, pkt := range dh.capture.all()[baseline:] {
		require.True(t, carriesMid(&pkt.Header, id, mid), "packet sn=%d (padding size %d) does not carry the mid %q",
			pkt.SequenceNumber, pkt.PaddingSize, mid)
	}

	// and retransmissions, which go on the RTX stream
	src := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 7000, Timestamp: 900000, SSRC: 0x33333333},
		Payload: distinctivePayload(0x55, 30),
	}
	raw, err := src.Marshal()
	require.NoError(t, err)
	_, err = dh.dt.RetransmitForTest(uint64(src.SequenceNumber), 7000, 900000, 900000, 0, raw, 0)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return len(cp.rtxHeaders()) >= 1
	}, 5*time.Second, 20*time.Millisecond, "no RTX packet")
	for _, hdr := range cp.rtxHeaders() {
		require.True(t, carriesMid(&hdr, id, mid), "RTX packet sn=%d does not carry the mid %q", hdr.SequenceNumber, mid)
	}
}

// Where sdes:mid is not negotiated (the subscriber peer connection of two), no
// packet carries the mid
func TestDownTrackSendsNoMidWhereNotNegotiated(t *testing.T) {
	h := vnettest.NewHosts(t)
	factory := buffer.NewFactoryOfBufferFactory(500, 500).CreateBufferFactory()
	p := pacer.NewPassThrough(logger.GetLogger(), newNullBWE())
	t.Cleanup(p.Stop)

	dh := newBoundDownTrack(t, h, factory, vp8CodecParams, p, vnettest.MediaEngineConfig{Video: true, HeaderExtensions: true})
	require.Zero(t, midExtensionID(dh), "sdes:mid negotiated without being registered")
	dh.dt.ForceForwardLayerForTest(buffer.VideoLayer{Spatial: 0, Temporal: 0})

	sn := uint16(5000)
	ts := uint32(180000)
	for i := 0; i < 10; i++ {
		forwardVP8KeyFrame(t, dh, sn, ts)
		sn++
		ts += 3000
		time.Sleep(50 * time.Millisecond)
	}
	require.Eventually(t, func() bool {
		return dh.capture.count() >= 5
	}, 10*time.Second, 20*time.Millisecond, "the forwarded media packets did not arrive")
	mid := dh.dt.GetTransceiver().Mid()
	for _, pkt := range dh.capture.all() {
		for _, extID := range pkt.Header.GetExtensionIDs() {
			require.NotEqual(t, mid, string(pkt.Header.GetExtension(extID)),
				"packet sn=%d carries the mid in extension %d", pkt.SequenceNumber, extID)
		}
	}
}

// END OPENVIDU BLOCK

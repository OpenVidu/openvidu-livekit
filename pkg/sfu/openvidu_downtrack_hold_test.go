// BEGIN OPENVIDU BLOCK
package sfu_test

import (
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/logger"

	"github.com/livekit/livekit-server/pkg/sfu"
	"github.com/livekit/livekit-server/pkg/sfu/buffer"
	"github.com/livekit/livekit-server/pkg/sfu/pacer"
	"github.com/livekit/livekit-server/pkg/sfu/sfufakes"
	"github.com/livekit/livekit-server/pkg/testutils/vnettest"
)

// newConnectedDownTrack is newBoundDownTrack with a DownTrack that beforeBind
// sees before it is bound, and that may not be writable.
func newConnectedDownTrack(t *testing.T, beforeBind func(dt *sfu.DownTrack)) *downTrackHarness {
	t.Helper()
	h := vnettest.NewHosts(t)
	factory := buffer.NewFactoryOfBufferFactory(500, 500).CreateBufferFactory()
	p := pacer.NewPassThrough(logger.GetLogger(), newNullBWE())
	t.Cleanup(p.Stop)

	me := vnettest.MediaEngineConfig{Video: true, SimulcastExtensions: true}
	sender := vnettest.NewPeerConnection(t, vnettest.PCConfig{Net: h.OfferNet, MediaEngine: me, BufferFactory: factory.GetOrNew})
	sub := vnettest.NewPeerConnection(t, vnettest.PCConfig{Net: h.AnswerNet, MediaEngine: me, BufferFactory: factory.GetOrNew})
	capture := captureTrack(sub)

	dt, err := sfu.NewDownTrack(sfu.DownTrackParams{
		Codecs:        []webrtc.RTPCodecParameters{vp8CodecParams},
		Receiver:      newFakeTrackReceiver(vp8CodecParams),
		BufferFactory: factory,
		Pacer:         p,
		Logger:        logger.GetLogger(),
		Listener:      &sfufakes.FakeDownTrackListener{},
		StreamID:      "fake-stream",
		SubID:         "fake-sub",
		MaxTrack:      500,
	})
	require.NoError(t, err)
	beforeBind(dt)

	tr, err := sender.AddTransceiverFromTrack(dt, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	require.NoError(t, err)
	dt.SetTransceiver(tr)
	vnettest.SignalPair(t, sender, sub)
	dt.SetConnected()
	return &downTrackHarness{dt: dt, capture: capture, sender: sender, sub: sub}
}

// A DownTrack held before it is bound sends nothing, once bound and connected,
// until it is released
func TestDownTrackHeldSendsNothingUntilReleased(t *testing.T) {
	dh := newConnectedDownTrack(t, func(dt *sfu.DownTrack) {
		require.True(t, dt.OpenViduHoldMedia())
	})
	dh.dt.ForceForwardLayerForTest(buffer.VideoLayer{Spatial: 0, Temporal: 0})

	sn, ts := uint16(5000), uint32(180000)
	forward := func() {
		forwardVP8KeyFrame(t, dh, sn, ts)
		sn++
		ts += 3000
	}
	for i := 0; i < 20; i++ {
		forward()
		time.Sleep(10 * time.Millisecond)
	}
	require.False(t, dh.dt.IsWritableForTest())
	require.Zero(t, dh.capture.count(), "a DownTrack held sent media")

	dh.dt.OpenViduReleaseMedia()
	require.True(t, dh.dt.IsWritableForTest(), "not writable once released")
	require.Eventually(t, func() bool {
		forward()
		return dh.capture.count() > 0
	}, 10*time.Second, 20*time.Millisecond, "no media once released")
}

// A DownTrack that is already bound may be sending: it is not held
func TestDownTrackBoundIsNotHeld(t *testing.T) {
	dh := newConnectedDownTrack(t, func(*sfu.DownTrack) {})
	require.Eventually(t, dh.dt.IsWritableForTest, 10*time.Second, 20*time.Millisecond)
	require.False(t, dh.dt.OpenViduHoldMedia())
	require.True(t, dh.dt.IsWritableForTest())
	dh.dt.OpenViduReleaseMedia()
	require.True(t, dh.dt.IsWritableForTest())
}

// END OPENVIDU BLOCK

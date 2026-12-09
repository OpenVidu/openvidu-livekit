// BEGIN OPENVIDU BLOCK
package rtc

import (
	"net"
	"strings"
	"testing"

	"github.com/pion/ice/v4"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"

	"github.com/livekit/livekit-server/pkg/rtc/transport/transportfakes"
	"github.com/livekit/livekit-server/pkg/sfu/buffer"
	"github.com/livekit/mediatransportutil/pkg/rtcconfig"
	"github.com/livekit/protocol/codecs/mime"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	lksdp "github.com/livekit/protocol/sdp"
)

const (
	testCandidateTCPHost   = "candidate:1 1 tcp 1671430143 192.0.2.10 7881 typ host tcptype passive"
	testCandidateUDPSrflx  = "candidate:2 1 udp 1694498815 198.51.100.10 7902 typ srflx raddr 192.0.2.10 rport 7902"
	testCandidateUDPHostA  = "candidate:3 1 udp 2130706431 192.0.2.10 7900 typ host"
	testCandidateUDPHostB  = "candidate:4 1 udp 2130706431 192.0.2.11 7901 typ host"
	testCandidateUnparsed  = "candidate:not a candidate"
	testCandidatesSessionLevel = "v=0\r\n" +
		"o=- 1 1 IN IP4 0.0.0.0\r\n" +
		"s=-\r\n" +
		"t=0 0\r\n" +
		"a=group:BUNDLE 0 1\r\n"
)

func testCandidatesMediaSection(kind, mid string, candidates ...string) string {
	section := "m=" + kind + " 9 UDP/TLS/RTP/SAVPF 96\r\n" +
		"c=IN IP4 0.0.0.0\r\n" +
		"a=mid:" + mid + "\r\n" +
		"a=ice-ufrag:ufrag\r\n"
	for i, c := range candidates {
		section += "a=" + c + "\r\n"
		if i == 0 {
			// an attribute between two candidates keeps its place
			section += "a=ice-pwd:pwd0123456789abcdefghij\r\n"
		}
	}
	return section + "a=end-of-candidates\r\n" + "a=rtpmap:96 VP8/90000\r\n"
}

func testCandidatesOf(t *testing.T, sd webrtc.SessionDescription) [][]string {
	t.Helper()
	parsed, err := sd.Unmarshal()
	require.NoError(t, err)
	var sections [][]string
	for _, m := range parsed.MediaDescriptions {
		var candidates []string
		for _, a := range m.Attributes {
			if a.IsICECandidate() {
				candidates = append(candidates, a.Key+":"+a.Value)
			}
		}
		sections = append(sections, candidates)
	}
	return sections
}

func TestOpenViduCandidatesByPriority(t *testing.T) {
	sd := webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP: testCandidatesSessionLevel +
			testCandidatesMediaSection("video", "0", testCandidateTCPHost, testCandidateUnparsed, testCandidateUDPSrflx, testCandidateUDPHostA, testCandidateUDPHostB) +
			testCandidatesMediaSection("audio", "1", testCandidateUDPHostB, testCandidateTCPHost, testCandidateUDPHostA),
	}

	ordered := openviduCandidatesByPriority(sd, logger.GetLogger())

	require.Equal(t, [][]string{
		{testCandidateUDPHostA, testCandidateUDPHostB, testCandidateUDPSrflx, testCandidateTCPHost, testCandidateUnparsed},
		{testCandidateUDPHostB, testCandidateUDPHostA, testCandidateTCPHost},
	}, testCandidatesOf(t, ordered), "by priority, the UDP host ones of the same priority in their own order, what cannot be parsed last")

	// Every other attribute keeps its place.
	before, err := sd.Unmarshal()
	require.NoError(t, err)
	after, err := ordered.Unmarshal()
	require.NoError(t, err)
	require.Equal(t, before.Attributes, after.Attributes)
	require.Len(t, after.MediaDescriptions, len(before.MediaDescriptions))
	for i, m := range after.MediaDescriptions {
		require.Len(t, m.Attributes, len(before.MediaDescriptions[i].Attributes))
		for j, a := range m.Attributes {
			if !a.IsICECandidate() {
				require.Equal(t, before.MediaDescriptions[i].Attributes[j], a)
			} else {
				require.True(t, before.MediaDescriptions[i].Attributes[j].IsICECandidate(), "a candidate took the place of another attribute")
			}
		}
	}

	// Already in order: returned as it is. (The SDP text is compared: Unmarshal
	// keeps the parsed SDP inside the SessionDescription.)
	require.Equal(t, ordered.SDP, openviduCandidatesByPriority(ordered, logger.GetLogger()).SDP)
	noCandidates := testCandidatesSessionLevel + testCandidatesMediaSection("video", "0")
	require.Equal(t, noCandidates, openviduCandidatesByPriority(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: noCandidates}, logger.GetLogger()).SDP)

	// Not SDP: returned as it is.
	require.Equal(t, "not sdp", openviduCandidatesByPriority(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: "not sdp"}, logger.GetLogger()).SDP)
}

func TestOpenViduOrderCandidatesByPriorityOfAttributes(t *testing.T) {
	attrs := []sdp.Attribute{
		sdp.NewPropertyAttribute("rtcp-mux"),
		sdp.NewAttribute("candidate", strings.TrimPrefix(testCandidateTCPHost, "candidate:")),
		sdp.NewAttribute("candidate", strings.TrimPrefix(testCandidateUDPHostA, "candidate:")),
	}
	require.True(t, openviduOrderCandidatesByPriority(attrs))
	require.Equal(t, sdp.NewPropertyAttribute("rtcp-mux"), attrs[0])
	require.Equal(t, strings.TrimPrefix(testCandidateUDPHostA, "candidate:"), attrs[1].Value)
	require.Equal(t, strings.TrimPrefix(testCandidateTCPHost, "candidate:"), attrs[2].Value)
	require.False(t, openviduOrderCandidatesByPriority(attrs), "nothing moves the second time")
}

// TestOpenViduOneShotAnswerListsUDPCandidatesFirst runs the WHIP signalling of
// a transport that has UDP and ICE-TCP host candidates, as a server with
// rtc.tcp_port does, many times: Pion lists them in either order, and ffmpeg's
// WHIP client gives up when the first host candidate of the answer is TCP.
func TestOpenViduOneShotAnswerListsUDPCandidatesFirst(t *testing.T) {
	codecs := []*livekit.Codec{{Mime: mime.MimeTypeVP8.String()}}
	loopback := net.IPv4(127, 0, 0, 1)

	firstOf := func(t *testing.T, candidates []string) ice.Candidate {
		t.Helper()
		require.NotEmpty(t, candidates)
		c, err := ice.UnmarshalCandidate(candidates[0])
		require.NoError(t, err)
		return c
	}
	requireByPriority := func(t *testing.T, candidates []string, what string) {
		t.Helper()
		var networks []string
		var previous uint32
		for i, value := range candidates {
			c, err := ice.UnmarshalCandidate(value)
			require.NoError(t, err)
			if i > 0 {
				require.LessOrEqual(t, c.Priority(), previous, "%s: candidates not listed by priority: %v", what, candidates)
			}
			previous = c.Priority()
			networks = append(networks, c.NetworkType().NetworkShort())
		}
		require.Contains(t, networks, "udp", "%s: no UDP candidate, the test proves nothing: %v", what, candidates)
		require.Contains(t, networks, "tcp", "%s: no TCP candidate, the test proves nothing: %v", what, candidates)
	}

	for range 16 {
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: loopback})
		require.NoError(t, err)
		tcpMux := webrtc.NewICETCPMux(nil, listener, 8)

		se := webrtc.SettingEngine{}
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4})
		se.SetIncludeLoopbackCandidate(true)
		se.SetIPFilter(func(ip net.IP) bool { return ip.Equal(loopback) })
		se.SetICETCPMux(tcpMux)

		tr, err := NewPCTransport(TransportParams{
			Config: &WebRTCConfig{
				WebRTCConfig:  rtcconfig.WebRTCConfig{SettingEngine: se},
				BufferFactory: buffer.NewFactoryOfBufferFactory(500, 200).CreateBufferFactory(),
			},
			EnabledPublishCodecs:     codecs,
			IsOfferer:                false,
			UseOneShotSignallingMode: true,
			Handler:                  &transportfakes.FakeHandler{},
		})
		require.NoError(t, err)

		var clientME webrtc.MediaEngine
		require.NoError(t, registerCodecs(&clientME, codecs, RTCPFeedbackConfig{}, false))
		client, err := webrtc.NewAPI(webrtc.WithMediaEngine(&clientME)).NewPeerConnection(webrtc.Configuration{})
		require.NoError(t, err)
		_, err = client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		require.NoError(t, err)
		offer, err := client.CreateOffer(nil)
		require.NoError(t, err)
		require.NoError(t, client.SetLocalDescription(offer))

		// The answer to the offer.
		require.NoError(t, tr.HandleRemoteDescription(offer, 1))
		answer, _, err := tr.GetAnswer()
		require.NoError(t, err)
		sections := testCandidatesOf(t, answer)
		require.NotEmpty(t, sections)
		requireByPriority(t, sections[0], "answer")
		require.Equal(t, "udp", firstOf(t, sections[0]).NetworkType().NetworkShort(), "first candidate of the answer")

		// The answer to an ICE restart.
		fragment := "m=video 9 UDP/TLS/RTP/SAVPF 96\r\n" +
			"a=mid:" + client.GetTransceivers()[0].Mid() + "\r\n" +
			"a=ice-ufrag:restartUfrag\r\n" +
			"a=ice-pwd:restartPwd0123456789abcdef\r\n" +
			"a=candidate:1 1 udp 2122260223 192.0.2.1 61764 typ host generation 0\r\n"
		answerFragment, err := tr.HandleICERestartSDPFragment(fragment)
		require.NoError(t, err)
		parsedFragment := &lksdp.SDPFragment{}
		require.NoError(t, parsedFragment.Unmarshal(answerFragment))
		requireByPriority(t, parsedFragment.Candidates(), "ICE restart answer")
		require.Equal(t, "udp", firstOf(t, parsedFragment.Candidates()).NetworkType().NetworkShort(), "first candidate of the ICE restart answer")

		require.NoError(t, client.Close())
		tr.Close()
		require.NoError(t, tcpMux.Close())
	}
}

// END OPENVIDU BLOCK

// BEGIN OPENVIDU BLOCK
package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/livekit"

	"github.com/livekit/livekit-server/pkg/rtc"
	"github.com/livekit/livekit-server/pkg/rtc/types/typesfakes"
)

func TestUsesPrivateCandidatesOnly(t *testing.T) {
	client := func(address, host string) *livekit.ClientInfo {
		info := &livekit.ClientInfo{Address: address}
		rtc.SetSignalHost(info, host)
		return info
	}
	manager := &RoomManager{egressPrivateIPs: []string{"10.30.0.23"}}

	// Egress that reaches the signalling endpoint through the private network
	require.True(t, manager.usesPrivateCandidatesOnly(livekit.ParticipantInfo_EGRESS, client("127.0.0.1", "127.0.0.1:7780")))
	require.True(t, manager.usesPrivateCandidatesOnly(livekit.ParticipantInfo_EGRESS, client("10.30.0.86", "master-node:7780")))
	// a node that did not record the host, or a request without it
	require.True(t, manager.usesPrivateCandidatesOnly(livekit.ParticipantInfo_EGRESS, client("127.0.0.1", "")))

	// Egress that connects to a public address, even when a local proxy hides where it comes from
	require.False(t, manager.usesPrivateCandidatesOnly(livekit.ParticipantInfo_EGRESS, client("127.0.0.1", "34.244.97.66:443")))
	// Egress that comes from a public address
	require.False(t, manager.usesPrivateCandidatesOnly(livekit.ParticipantInfo_EGRESS, client("54.217.18.206", "10.30.0.23:7880")))

	// the other participants are never restricted
	require.False(t, manager.usesPrivateCandidatesOnly(livekit.ParticipantInfo_STANDARD, client("127.0.0.1", "127.0.0.1:7780")))
	require.False(t, manager.usesPrivateCandidatesOnly(livekit.ParticipantInfo_INGRESS, client("10.30.0.86", "master-node:7780")))

	// a node without private network, or with egress_public_candidates, restricts nothing
	require.False(t, (&RoomManager{}).usesPrivateCandidatesOnly(livekit.ParticipantInfo_EGRESS, client("127.0.0.1", "127.0.0.1:7780")))
}

type restrictedParticipant struct {
	*typesfakes.FakeLocalParticipant
}

func (restrictedParticipant) UsesPrivateCandidatesOnly() bool {
	return true
}

// A participant restricted to the private network gets no STUN or TURN server, whatever the
// signalling connection of its later requests looks like.
func TestRestrictedParticipantGetsNoICEServers(t *testing.T) {
	participant := restrictedParticipant{&typesfakes.FakeLocalParticipant{}}
	participant.KindReturns(livekit.ParticipantInfo_STANDARD)
	require.Nil(t, (&RoomManager{}).iceServersForParticipant("key", "room", participant, false))
}

// END OPENVIDU BLOCK

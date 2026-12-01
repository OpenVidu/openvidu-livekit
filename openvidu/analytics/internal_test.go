// Copyright 2026 OpenVidu
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package analytics

import (
	"context"
	"testing"
	"time"

	"github.com/livekit/protocol/livekit"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// internalAgent returns a hidden AGENT participant with the internal mark set to mark.
func internalAgent(sid string, mark string) *livekit.ParticipantInfo {
	agent := participantInfo(sid, "meet.chatStore", livekit.ParticipantInfo_AGENT, at("1s"))
	agent.Permission.Hidden = true
	agent.Attributes = map[string]string{internalMark: mark}
	return agent
}

func internalRoomCreated(ev *events, sid string, metadata string) *livekit.AnalyticsEvent {
	event := ev.roomCreated(sid, "room-"+sid, at("0s"))
	event.Room.Metadata = metadata
	return event
}

func TestInternalParticipantDecision(t *testing.T) {
	notHidden := internalAgent("PA_1", "meet")
	notHidden.Permission.Hidden = false
	withoutPermission := internalAgent("PA_2", "meet")
	withoutPermission.Permission = nil
	notAgent := internalAgent("PA_3", "meet")
	notAgent.Kind = livekit.ParticipantInfo_STANDARD
	withoutMark := internalAgent("PA_4", "meet")
	withoutMark.Attributes = map[string]string{"role": "host"}

	for name, participant := range map[string]*livekit.ParticipantInfo{
		"not hidden":         notHidden,
		"without permission": withoutPermission,
		"not an agent":       notAgent,
		"without the mark":   withoutMark,
		"empty mark":         internalAgent("PA_5", ""),
	} {
		var ev events
		filter := newInternalFilter()
		require.False(t, filter.leavesOutEvent(ev.joined("RM_1", participant, at("1s"))), name)
		require.False(t, filter.leavesOutEvent(ev.active("RM_1", participant, at("2s"))), name)
	}

	var ev events
	filter := newInternalFilter()
	agent := internalAgent("PA_m", "meet")
	require.True(t, filter.leavesOutEvent(ev.joined("RM_1", agent, at("1s"))))
	require.True(t, filter.leavesOutEvent(ev.left("RM_1", agent, at("1m"), livekit.DisconnectReason_CLIENT_INITIATED)))
}

func TestInternalRoomDecision(t *testing.T) {
	for name, metadata := range map[string]string{
		"empty":         "",
		"invalid JSON":  "{openvidu.internal",
		"text":          "openvidu.internal",
		"array":         `["openvidu.internal"]`,
		"null":          "null",
		"non-string":    `{"openvidu.internal":true}`,
		"number":        `{"openvidu.internal":1}`,
		"empty mark":    `{"openvidu.internal":""}`,
		"other key":     `{"createdBy":"meet.chatStore"}`,
		"nested object": `{"openvidu":{"internal":"meet"}}`,
	} {
		var ev events
		filter := newInternalFilter()
		require.False(t, filter.leavesOutEvent(internalRoomCreated(&ev, "RM_1", metadata)), name)
		require.False(t, filter.leavesOutStat(stat("RM_1", "PA_a", "TR_a", livekit.StreamType_UPSTREAM, at("1m"), 4, 100)), name)
	}

	var ev events
	filter := newInternalFilter()
	require.True(t, filter.leavesOutEvent(internalRoomCreated(&ev, "RM_i", `{"createdBy":"meet.chatStore","openvidu.internal":"meet"}`)))
	require.False(t, filter.leavesOutEvent(ev.roomEnded("RM_1", "r", at("0s"), at("1m"), livekit.RoomEndReason_ROOM_END_API_DELETE)),
		"a room without the mark")
}

func TestInternalSidsLeaveOutWhatNamesThem(t *testing.T) {
	var ev events
	filter := newInternalFilter()
	agent := internalAgent("PA_m", "meet")
	alice := participantInfo("PA_a", "alice", livekit.ParticipantInfo_STANDARD, at("1s"))
	aliceMic, agentMic := microphoneTrack("TR_a"), microphoneTrack("TR_m")
	require.True(t, filter.leavesOutEvent(internalRoomCreated(&ev, "RM_i", `{"openvidu.internal":"meet"}`)))
	require.True(t, filter.leavesOutEvent(ev.joined("RM_1", agent, at("1s"))))
	require.False(t, filter.leavesOutEvent(ev.joined("RM_1", alice, at("1s"))))

	for _, c := range []struct {
		name  string
		event *livekit.AnalyticsEvent
	}{
		{"track of the internal participant", ev.track(livekit.AnalyticsEventType_TRACK_PUBLISHED, "RM_1", agent, agentMic, at("2s"))},
		{"subscription request to its track", ev.subscription(livekit.AnalyticsEventType_TRACK_SUBSCRIBE_REQUESTED, "RM_1", "PA_a", agentMic, agent, at("3s"))},
		{"subscription by the internal participant", ev.subscription(livekit.AnalyticsEventType_TRACK_SUBSCRIBED, "RM_1", "PA_m", aliceMic, alice, at("3s"))},
		{"egress of the internal room", ev.egress(livekit.AnalyticsEventType_EGRESS_STARTED,
			roomCompositeEgress("EG_1", "RM_i", livekit.EgressStatus_EGRESS_STARTING, at("4s"), at("4s")), at("4s"))},
		{"ingress of the internal room", ev.ingress(livekit.AnalyticsEventType_INGRESS_STARTED,
			rtmpIngress("IN_1", "room-RM_i", ingressState(livekit.IngressState_ENDPOINT_PUBLISHING, "RM_i", "res_1", at("4s"), time.Time{})), at("4s"))},
		{"participant of the internal room", ev.joined("RM_i", participantInfo("PA_x", "x", livekit.ParticipantInfo_STANDARD, at("1s")), at("1s"))},
	} {
		require.True(t, filter.leavesOutEvent(c.event), c.name)
	}
	require.False(t, filter.leavesOutEvent(ev.track(livekit.AnalyticsEventType_TRACK_PUBLISHED, "RM_1", alice, aliceMic, at("2s"))),
		"a track of alice")
	require.False(t, filter.leavesOutEvent(ev.subscription(livekit.AnalyticsEventType_TRACK_SUBSCRIBED, "RM_1", "PA_b", aliceMic, alice, at("3s"))),
		"a subscription of bob to alice")

	require.True(t, filter.leavesOutStat(stat("RM_1", "PA_m", "TR_a", livekit.StreamType_DOWNSTREAM, at("1m"), 4, 100)))
	require.True(t, filter.leavesOutStat(stat("RM_1", "PA_a", "TR_m", livekit.StreamType_DOWNSTREAM, at("1m"), 4, 100)))
	require.True(t, filter.leavesOutStat(stat("RM_i", "PA_x", "TR_x", livekit.StreamType_UPSTREAM, at("1m"), 4, 100)))
	require.False(t, filter.leavesOutStat(stat("RM_1", "PA_a", "TR_a", livekit.StreamType_UPSTREAM, at("1m"), 4, 100)))
}

func TestInternalSubscriptionRemembersThePublishersTrack(t *testing.T) {
	var ev events
	filter := newInternalFilter()
	agent := internalAgent("PA_m", "meet")
	agentMic := microphoneTrack("TR_m")
	require.True(t, filter.leavesOutEvent(ev.joined("RM_1", agent, at("1s"))))
	require.True(t, filter.leavesOutEvent(ev.subscription(livekit.AnalyticsEventType_TRACK_SUBSCRIBED, "RM_1", "PA_a", agentMic, agent, at("3s"))))
	require.True(t, filter.leavesOutStat(stat("RM_1", "PA_a", "TR_m", livekit.StreamType_DOWNSTREAM, at("1m"), 4, 100)))
}

func TestInternalEntryDoneAfterATransientError(t *testing.T) {
	store := &fakeStore{failures: 1, failWith: mongo.CommandError{Code: 10107, Message: "not primary"}}
	p := newTestProcessor(t, store)
	var ev events
	agent := internalAgent("PA_m", "meet")
	alice := participantInfo("PA_a", "alice", livekit.ParticipantInfo_STANDARD, at("1s"))
	entries := []*eventEntry{
		{event: ev.roomCreated("RM_1", "r", at("0s"))},
		{event: ev.joined("RM_1", agent, at("1s"))},
		{event: ev.joined("RM_1", alice, at("1s"))},
		{event: internalRoomCreated(&ev, "RM_i", `{"openvidu.internal":"meet"}`)},
	}
	stats := []*statsEntry{{stats: []*livekit.AnalyticsStat{
		stat("RM_1", "PA_m", "TR_x", livekit.StreamType_DOWNSTREAM, at("1m"), 4, 100),
		stat("RM_1", "PA_a", "TR_a", livekit.StreamType_UPSTREAM, at("1m"), 4, 100),
	}}}

	require.Error(t, p.apply(context.Background(), entries, stats))
	require.True(t, entries[1].done())
	require.True(t, entries[3].done())
	require.False(t, entries[0].done())
	require.False(t, entries[2].done())
	require.Len(t, stats[0].stats, 1)

	require.NoError(t, p.apply(context.Background(), entries, stats))
	for _, entry := range entries {
		require.True(t, entry.done())
	}
	require.Equal(t, []string{entries[0].event.GetId(), entries[2].event.GetId()}, store.writtenEvents())
	require.Equal(t, 1, store.stats)
	require.EqualValues(t, 1, p.takeHostedRooms())
	_, learned := p.cache.identities.Get("PA_m")
	require.False(t, learned, "an internal participant is not learned")
}

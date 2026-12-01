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
	"encoding/json"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/livekit/protocol/livekit"
)

// internalMark is the participant attribute, and the key of a room's JSON metadata, that marks an internal service of
// an OpenVidu product.
const internalMark = "openvidu.internal"

// Sizes bound the memory of the internal services a node remembers.
const (
	internalRoomCacheSize        = 10_000
	internalParticipantCacheSize = 10_000
	internalTrackCacheSize       = 20_000
)

// internalFilter leaves out the internal services of OpenVidu products: internal participants, internal rooms and
// every event and stat that names them or the tracks those participants publish. A node sees every event of the rooms
// it hosts, so it remembers their sids from the events that mark them.
type internalFilter struct {
	rooms        *lru.Cache[string, struct{}]
	participants *lru.Cache[string, struct{}]
	tracks       *lru.Cache[string, struct{}]
}

func newInternalFilter() *internalFilter {
	rooms, _ := lru.New[string, struct{}](internalRoomCacheSize)
	participants, _ := lru.New[string, struct{}](internalParticipantCacheSize)
	tracks, _ := lru.New[string, struct{}](internalTrackCacheSize)
	return &internalFilter{rooms: rooms, participants: participants, tracks: tracks}
}

// leavesOutEvent reports whether event is about an internal service; events must come in the order they were emitted.
func (f *internalFilter) leavesOutEvent(event *livekit.AnalyticsEvent) bool {
	if event.GetType() == livekit.AnalyticsEventType_ROOM_CREATED && isInternalRoom(event.GetRoom()) {
		remember(f.rooms, event.GetRoom().GetSid())
		return true
	}
	if isInternalParticipant(event.GetParticipant()) {
		remember(f.participants, event.GetParticipant().GetSid())
		return true
	}
	participantSid := firstNonEmpty(event.GetParticipantId(), event.GetParticipant().GetSid())
	trackSid := firstNonEmpty(event.GetTrackId(), event.GetTrack().GetSid())
	switch event.GetType() {
	case livekit.AnalyticsEventType_TRACK_PUBLISHED:
		if contains(f.participants, participantSid) {
			remember(f.tracks, trackSid)
		}
	case livekit.AnalyticsEventType_TRACK_SUBSCRIBED:
		if contains(f.participants, event.GetPublisher().GetSid()) {
			remember(f.tracks, trackSid)
		}
	}
	return contains(f.rooms, event.GetRoomId(), event.GetRoom().GetSid(), event.GetEgress().GetRoomId(),
		event.GetIngress().GetState().GetRoomId()) ||
		contains(f.participants, participantSid, event.GetPublisher().GetSid()) ||
		contains(f.tracks, trackSid)
}

// leavesOutStat reports whether stat is about an internal room, participant or track.
func (f *internalFilter) leavesOutStat(stat *livekit.AnalyticsStat) bool {
	return contains(f.rooms, stat.GetRoomId()) || contains(f.participants, stat.GetParticipantId()) ||
		contains(f.tracks, stat.GetTrackId())
}

// isInternalParticipant holds for a hidden AGENT with a non-empty internal mark: kind and hidden come only from a
// token signed with the API secret, while a participant may be allowed to set its own attributes.
func isInternalParticipant(participant *livekit.ParticipantInfo) bool {
	return participant.GetKind() == livekit.ParticipantInfo_AGENT && participant.GetPermission().GetHidden() &&
		participant.GetAttributes()[internalMark] != ""
}

// isInternalRoom holds for a room whose metadata is a JSON object with the internal mark as a non-empty string.
func isInternalRoom(room *livekit.Room) bool {
	var metadata map[string]any
	if err := json.Unmarshal([]byte(room.GetMetadata()), &metadata); err != nil {
		return false
	}
	mark, _ := metadata[internalMark].(string)
	return mark != ""
}

func remember(cache *lru.Cache[string, struct{}], sid string) {
	if sid != "" {
		cache.Add(sid, struct{}{})
	}
}

func contains(cache *lru.Cache[string, struct{}], sids ...string) bool {
	for _, sid := range sids {
		if sid != "" && cache.Contains(sid) {
			return true
		}
	}
	return false
}

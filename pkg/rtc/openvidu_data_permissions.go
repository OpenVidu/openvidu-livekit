// BEGIN OPENVIDU BLOCK
package rtc

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"

	"github.com/livekit/livekit-server/pkg/rtc/types"
)

const (
	// DataPermissionsAttribute holds the data topics a participant publishes and receives, as
	// {"publish":["chat.all.*"],"subscribe":["chat.all.*","chat.moderators.*"]}. Only the server sets it.
	DataPermissionsAttribute = "openvidu.data.permissions"

	dataAttributePrefix = "openvidu.data."
	// A participant sends a header, its chunks and a trailer for each stream, so only a client that
	// leaves streams open reaches this many at once.
	maxOpenDataStreams = 64
	// The server writes the attribute, so a node sees few distinct values.
	maxCachedDataPatterns = 256
)

// dataPatterns are the topics a participant publishes and receives: a pattern is a topic, or a
// prefix when it ends with "*".
type dataPatterns struct {
	Publish   []string `json:"publish"`
	Subscribe []string `json:"subscribe"`
}

type senderStreams struct {
	lock   sync.Mutex
	topics map[string]string
}

// DataPermissions restricts the data of the participants with the attribute DataPermissionsAttribute
// to the topics it lists: they publish only the topics of "publish" and receive only those of
// "subscribe". A participant without the attribute, and a packet without a topic, are treated as in
// LiveKit.
//
// The topic of a stream travels only in its header: the topic of each stream is remembered, per
// sender, until its trailer, so that its chunks and trailer get the same decision. A chunk or a
// trailer of a stream whose header was not seen has an unknown topic, which no pattern grants.
//
// The topic of a data track is its name, which the server reads also when its frames are encrypted.
//
// A nil *DataPermissions restricts nothing.
type DataPermissions struct {
	streams sync.Map // livekit.ParticipantID -> *senderStreams

	patterns       sync.Map // attribute value -> *dataPatterns
	cachedPatterns atomic.Int32
}

func NewDataPermissions() *DataPermissions {
	return &DataPermissions{}
}

// ReceiveFilter is the filter of the receivers of data packets, nil when nothing is restricted.
func (d *DataPermissions) ReceiveFilter() types.ReceiveFilter {
	if d == nil {
		return nil
	}
	return d
}

// CanPublish says whether the packet that sender, with grants, published is forwarded.
func (d *DataPermissions) CanPublish(sender livekit.ParticipantID, grants *auth.ClaimGrants, dp *livekit.DataPacket) bool {
	if d == nil {
		return true
	}

	patterns, restricted := d.patternsOf(grants)

	if header := dp.GetStreamHeader(); header != nil {
		// a stream with its content in the header ends with it: no chunk or trailer follows
		opened := header.InlineContent != nil || d.openStream(sender, header.GetStreamId(), header.GetTopic())
		return !restricted || (opened && grantsTopic(patterns.Publish, header.GetTopic(), true))
	}

	if !restricted {
		return true
	}
	topic, known := d.topicOf(sender, dp)
	return grantsTopic(patterns.Publish, topic, known)
}

// Forwarded forgets the stream of a trailer once it has gone to its receivers.
func (d *DataPermissions) Forwarded(sender livekit.ParticipantID, dp *livekit.DataPacket) {
	trailer := dp.GetStreamTrailer()
	if d == nil || trailer == nil {
		return
	}

	if value, found := d.streams.Load(sender); found {
		streams := value.(*senderStreams)
		streams.lock.Lock()
		delete(streams.topics, trailer.GetStreamId())
		streams.lock.Unlock()
	}
}

// Forget drops the open streams of a participant that left.
func (d *DataPermissions) Forget(sender livekit.ParticipantID) {
	if d != nil {
		d.streams.Delete(sender)
	}
}

// CanReceiveDataPacket says whether the participant with grants receives the packet.
func (d *DataPermissions) CanReceiveDataPacket(grants *auth.ClaimGrants, dp *livekit.DataPacket) bool {
	patterns, restricted := d.patternsOf(grants)
	if !restricted {
		return true
	}

	topic, known := d.topicOf(livekit.ParticipantID(dp.GetParticipantSid()), dp)
	return grantsTopic(patterns.Subscribe, topic, known)
}

// CanPublishTrack says whether the packets of the data track that a participant with grants publishes
// are forwarded. The name of a data track is its topic.
func (d *DataPermissions) CanPublishTrack(grants *auth.ClaimGrants, name string) bool {
	if d == nil {
		return true
	}
	patterns, restricted := d.patternsOf(grants)
	return !restricted || grantsTopic(patterns.Publish, name, true)
}

// CanReceiveTrack says whether the participant with grants receives the packets of the data track.
func (d *DataPermissions) CanReceiveTrack(grants *auth.ClaimGrants, name string) bool {
	if d == nil {
		return true
	}
	patterns, restricted := d.patternsOf(grants)
	return !restricted || grantsTopic(patterns.Subscribe, name, true)
}

// SetsReservedAttributes says whether an update names an attribute only the server can set.
func (d *DataPermissions) SetsReservedAttributes(attributes map[string]string) bool {
	if d == nil {
		return false
	}

	for key := range attributes {
		if strings.HasPrefix(key, dataAttributePrefix) {
			return true
		}
	}
	return false
}

// patternsOf returns the patterns of a participant, and false when it is not restricted. A value
// that is not valid grants no topic.
func (d *DataPermissions) patternsOf(grants *auth.ClaimGrants) (*dataPatterns, bool) {
	if grants == nil {
		return nil, false
	}
	value, found := grants.Attributes[DataPermissionsAttribute]
	if !found {
		return nil, false
	}

	if cached, found := d.patterns.Load(value); found {
		return cached.(*dataPatterns), true
	}

	patterns := &dataPatterns{}
	if err := json.Unmarshal([]byte(value), patterns); err != nil {
		patterns = &dataPatterns{}
	}
	if d.cachedPatterns.Add(1) > maxCachedDataPatterns {
		d.patterns.Clear()
		d.cachedPatterns.Store(1)
	}
	d.patterns.Store(value, patterns)
	return patterns, true
}

// topicOf returns the topic of a packet, and false when it is a stream whose header was not seen.
// A packet without a topic has the topic "".
func (d *DataPermissions) topicOf(sender livekit.ParticipantID, dp *livekit.DataPacket) (string, bool) {
	switch payload := dp.GetValue().(type) {
	case *livekit.DataPacket_User:
		return payload.User.GetTopic(), true

	case *livekit.DataPacket_StreamHeader:
		return payload.StreamHeader.GetTopic(), true

	case *livekit.DataPacket_StreamChunk:
		return d.streamTopic(sender, payload.StreamChunk.GetStreamId())

	case *livekit.DataPacket_StreamTrailer:
		return d.streamTopic(sender, payload.StreamTrailer.GetStreamId())
	}
	return "", true
}

// openStream remembers the topic of a stream, and refuses it when the sender has too many open.
func (d *DataPermissions) openStream(sender livekit.ParticipantID, streamID string, topic string) bool {
	value, found := d.streams.Load(sender)
	if !found {
		value, _ = d.streams.LoadOrStore(sender, &senderStreams{topics: make(map[string]string)})
	}
	streams := value.(*senderStreams)

	streams.lock.Lock()
	defer streams.lock.Unlock()

	if _, open := streams.topics[streamID]; !open && len(streams.topics) >= maxOpenDataStreams {
		return false
	}

	streams.topics[streamID] = topic
	return true
}

func (d *DataPermissions) streamTopic(sender livekit.ParticipantID, streamID string) (string, bool) {
	value, found := d.streams.Load(sender)
	if !found {
		return "", false
	}
	streams := value.(*senderStreams)

	streams.lock.Lock()
	defer streams.lock.Unlock()

	topic, found := streams.topics[streamID]
	return topic, found
}

func grantsTopic(patterns []string, topic string, known bool) bool {
	if !known {
		return false
	}
	if topic == "" {
		return true
	}

	for _, pattern := range patterns {
		if prefix, wildcard := strings.CutSuffix(pattern, "*"); wildcard {
			if strings.HasPrefix(topic, prefix) {
				return true
			}
		} else if pattern == topic {
			return true
		}
	}
	return false
}

// END OPENVIDU BLOCK

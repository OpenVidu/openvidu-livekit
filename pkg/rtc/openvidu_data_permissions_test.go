// BEGIN OPENVIDU BLOCK
package rtc

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/datatrack"
	"github.com/livekit/protocol/livekit"

	"github.com/livekit/livekit-server/pkg/routing/routingfakes"
	"github.com/livekit/livekit-server/pkg/rtc/types"
	"github.com/livekit/livekit-server/pkg/rtc/types/typesfakes"
)

const dataSender = livekit.ParticipantID("PA_sender")

const (
	moderatorTopics = `{"publish":["chat.all.*","chat.moderators.*"],"subscribe":["chat.all.*","chat.moderators.*"]}`
	speakerTopics   = `{"publish":["chat.all.*"],"subscribe":["chat.all.*"]}`
	readerTopics    = `{"publish":[],"subscribe":["chat.all.*"]}`
	noTopics        = `{}`
)

func topicGrants(value string) *auth.ClaimGrants {
	return &auth.ClaimGrants{Video: &auth.VideoGrant{}, Attributes: map[string]string{DataPermissionsAttribute: value}}
}

func unrestrictedGrants() *auth.ClaimGrants {
	return &auth.ClaimGrants{Video: &auth.VideoGrant{}, Attributes: map[string]string{"hand": "raised"}}
}

func userPacket(topic string) *livekit.DataPacket {
	user := &livekit.UserPacket{}
	if topic != "" {
		user.Topic = proto.String(topic)
	}
	return &livekit.DataPacket{ParticipantSid: string(dataSender), Value: &livekit.DataPacket_User{User: user}}
}

func streamHeader(streamID, topic string) *livekit.DataPacket {
	return &livekit.DataPacket{
		ParticipantSid: string(dataSender),
		Value: &livekit.DataPacket_StreamHeader{StreamHeader: &livekit.DataStream_Header{
			StreamId:      streamID,
			Topic:         topic,
			ContentHeader: &livekit.DataStream_Header_TextHeader{TextHeader: &livekit.DataStream_TextHeader{}},
		}},
	}
}

func streamChunk(streamID string) *livekit.DataPacket {
	return &livekit.DataPacket{
		ParticipantSid: string(dataSender),
		Value:          &livekit.DataPacket_StreamChunk{StreamChunk: &livekit.DataStream_Chunk{StreamId: streamID, Content: []byte("hi")}},
	}
}

func streamTrailer(streamID string) *livekit.DataPacket {
	return &livekit.DataPacket{
		ParticipantSid: string(dataSender),
		Value:          &livekit.DataPacket_StreamTrailer{StreamTrailer: &livekit.DataStream_Trailer{StreamId: streamID}},
	}
}

func openStreams(d *DataPermissions, sender livekit.ParticipantID) int {
	value, found := d.streams.Load(sender)
	if !found {
		return 0
	}
	streams := value.(*senderStreams)
	streams.lock.Lock()
	defer streams.lock.Unlock()
	return len(streams.topics)
}

func TestTopicPatterns(t *testing.T) {
	patterns := []string{"chat", "chat.moderators.*", "meet.*"}
	for _, topic := range []string{"chat", "chat.moderators.message", "chat.moderators.", "meet.signal.recording", ""} {
		require.True(t, grantsTopic(patterns, topic, true), topic)
	}
	for _, topic := range []string{"chat.all.message", "chat.moderators", "chatroom", "lk.chat", "meet"} {
		require.False(t, grantsTopic(patterns, topic, true), topic)
	}

	// a prefix covers every topic that starts with it, whatever follows
	require.True(t, grantsTopic([]string{"chat.*"}, "chat.moderators.message", true))
	require.True(t, grantsTopic([]string{"chat*"}, "chatroom", true))
	require.True(t, grantsTopic([]string{"*"}, "lk.chat", true))
	// only a trailing "*" is a wildcard
	require.False(t, grantsTopic([]string{"chat.*.message"}, "chat.all.message", true))
	require.True(t, grantsTopic([]string{"chat.*.message"}, "chat.*.message", true))

	// a packet without a topic is granted, one of an unknown stream is not
	require.True(t, grantsTopic(nil, "", true))
	require.False(t, grantsTopic([]string{"*"}, "", false))
}

func TestNilDataPermissionsRestrictNothing(t *testing.T) {
	var d *DataPermissions
	require.Nil(t, d.ReceiveFilter())
	require.True(t, d.CanPublish(dataSender, topicGrants(noTopics), userPacket("chat.moderators.message")))
	require.False(t, d.SetsReservedAttributes(map[string]string{DataPermissionsAttribute: speakerTopics}))
	d.Forwarded(dataSender, streamTrailer("s"))
	d.Forget(dataSender)
}

func TestParticipantsWithoutTheAttributeAreNotRestricted(t *testing.T) {
	d := NewDataPermissions()
	for _, grants := range []*auth.ClaimGrants{nil, unrestrictedGrants()} {
		require.True(t, d.CanPublish(dataSender, grants, userPacket("chat.moderators.message")))
		require.True(t, d.CanReceiveDataPacket(grants, userPacket("chat.moderators.message")))
		require.True(t, d.CanPublish(dataSender, grants, streamHeader("s", "chat.moderators.message")))
		require.True(t, d.CanPublish(dataSender, grants, streamChunk("s")))
		require.True(t, d.CanPublish(dataSender, grants, streamChunk("unknown")))
		require.True(t, d.CanReceiveDataPacket(grants, streamChunk("unknown")))
	}
}

func TestPublishIsDeniedOutOfThePatterns(t *testing.T) {
	d := NewDataPermissions()
	moderator := topicGrants(moderatorTopics)
	speaker := topicGrants(speakerTopics)
	reader := topicGrants(readerTopics)

	require.True(t, d.CanPublish(dataSender, moderator, userPacket("chat.moderators.message")))
	require.True(t, d.CanPublish(dataSender, moderator, userPacket("chat.all.reaction")))

	require.True(t, d.CanPublish(dataSender, speaker, userPacket("chat.all.edit")))
	require.False(t, d.CanPublish(dataSender, speaker, userPacket("chat.moderators.message")))
	// every topic out of the patterns is denied, LiveKit's own included
	require.False(t, d.CanPublish(dataSender, speaker, userPacket("whiteboard")))
	require.False(t, d.CanPublish(dataSender, speaker, userPacket("lk.chat")))

	require.False(t, d.CanPublish(dataSender, reader, userPacket("chat.all.message")))
	require.False(t, d.CanPublish(dataSender, topicGrants(noTopics), userPacket("chat.all.message")))

	// packets without a topic are not restricted
	require.True(t, d.CanPublish(dataSender, reader, userPacket("")))
	require.True(t, d.CanPublish(dataSender, reader, &livekit.DataPacket{
		Value: &livekit.DataPacket_RpcRequest{RpcRequest: &livekit.RpcRequest{Method: "chat.all.message"}},
	}))
}

func TestAnInvalidAttributeGrantsNoTopic(t *testing.T) {
	d := NewDataPermissions()
	for _, value := range []string{"chat.all.*", `{"publish":"chat.all.*"}`, "{"} {
		require.False(t, d.CanPublish(dataSender, topicGrants(value), userPacket("chat.all.message")), value)
		require.False(t, d.CanReceiveDataPacket(topicGrants(value), userPacket("chat.all.message")), value)
		require.True(t, d.CanPublish(dataSender, topicGrants(value), userPacket("")), value)
	}
}

func TestTheParsedPatternsAreBounded(t *testing.T) {
	d := NewDataPermissions()
	for i := range maxCachedDataPatterns + 10 {
		value := fmt.Sprintf(`{"publish":["topic.%d"]}`, i)
		require.True(t, d.CanPublish(dataSender, topicGrants(value), userPacket(fmt.Sprintf("topic.%d", i))))
	}
	require.LessOrEqual(t, d.cachedPatterns.Load(), int32(maxCachedDataPatterns))
}

func TestStreamChunksFollowTheirHeader(t *testing.T) {
	d := NewDataPermissions()
	speaker := topicGrants(speakerTopics)

	require.False(t, d.CanPublish(dataSender, speaker, streamHeader("denied", "chat.moderators.message")))
	require.False(t, d.CanPublish(dataSender, speaker, streamChunk("denied")))
	require.False(t, d.CanPublish(dataSender, speaker, streamTrailer("denied")))

	require.True(t, d.CanPublish(dataSender, speaker, streamHeader("allowed", "chat.all.message")))
	require.True(t, d.CanPublish(dataSender, speaker, streamChunk("allowed")))
	require.True(t, d.CanPublish(dataSender, speaker, streamTrailer("allowed")))

	// a stream without a topic is not restricted
	require.True(t, d.CanPublish(dataSender, speaker, streamHeader("no topic", "")))
	require.True(t, d.CanPublish(dataSender, speaker, streamChunk("no topic")))
	require.True(t, d.CanReceiveDataPacket(speaker, streamChunk("no topic")))

	// one whose header was not seen has an unknown topic
	require.False(t, d.CanPublish(dataSender, speaker, streamChunk("unknown")))
	require.False(t, d.CanReceiveDataPacket(speaker, streamChunk("unknown")))
}

func TestStreamsOfOneSenderDoNotDecideAnother(t *testing.T) {
	d := NewDataPermissions()
	require.True(t, d.CanPublish(dataSender, topicGrants(moderatorTopics), streamHeader("s", "chat.moderators.message")))
	_, known := d.streamTopic("PA_other", "s")
	require.False(t, known)
}

func TestARevokedTopicStopsTheRestOfItsStream(t *testing.T) {
	d := NewDataPermissions()
	require.True(t, d.CanPublish(dataSender, topicGrants(moderatorTopics), streamHeader("s", "chat.moderators.message")))
	require.False(t, d.CanPublish(dataSender, topicGrants(speakerTopics), streamChunk("s")))
}

func TestTrailerClosesTheStreamOnceForwarded(t *testing.T) {
	d := NewDataPermissions()
	moderator := topicGrants(moderatorTopics)
	require.True(t, d.CanPublish(dataSender, moderator, streamHeader("s", "chat.moderators.message")))
	require.True(t, d.CanPublish(dataSender, moderator, streamTrailer("s")))

	// receivers are filtered before Forwarded, with the stream still known
	require.False(t, d.CanReceiveDataPacket(topicGrants(speakerTopics), streamTrailer("s")))
	require.True(t, d.CanReceiveDataPacket(moderator, streamTrailer("s")))

	d.Forwarded(dataSender, streamTrailer("s"))
	require.Zero(t, openStreams(d, dataSender))
}

func TestTooManyOpenStreamsAreRefused(t *testing.T) {
	d := NewDataPermissions()
	moderator := topicGrants(moderatorTopics)
	for i := range maxOpenDataStreams {
		require.True(t, d.CanPublish(dataSender, moderator, streamHeader(fmt.Sprint(i), "chat.moderators.message")))
	}
	require.False(t, d.CanPublish(dataSender, moderator, streamHeader("one more", "chat.moderators.message")))
	// the header of an open stream, sent again, is not a new one
	require.True(t, d.CanPublish(dataSender, moderator, streamHeader("0", "chat.moderators.message")))
	// a participant without the attribute is not refused, its stream is just not followed
	require.True(t, d.CanPublish(dataSender, unrestrictedGrants(), streamHeader("unrestricted", "chat.all.message")))
	_, known := d.streamTopic(dataSender, "unrestricted")
	require.False(t, known)

	d.Forwarded(dataSender, streamTrailer("0"))
	require.True(t, d.CanPublish(dataSender, moderator, streamHeader("one more", "chat.moderators.message")))

	d.Forget(dataSender)
	require.Zero(t, openStreams(d, dataSender))
}

func TestAStreamSentInItsHeaderIsNotLeftOpen(t *testing.T) {
	d := NewDataPermissions()
	speaker := topicGrants(speakerTopics)
	inline := func(streamID, topic string) *livekit.DataPacket {
		header := streamHeader(streamID, topic)
		header.GetStreamHeader().InlineContent = []byte("hi")
		return header
	}

	for i := range maxOpenDataStreams * 2 {
		require.True(t, d.CanPublish(dataSender, speaker, inline(fmt.Sprint(i), "chat.all.message")), i)
	}
	require.Zero(t, openStreams(d, dataSender))

	require.False(t, d.CanPublish(dataSender, speaker, inline("denied", "chat.moderators.message")))
	require.False(t, d.CanReceiveDataPacket(speaker, inline("denied", "chat.moderators.message")))
	// content sent after it has no known topic
	require.False(t, d.CanPublish(dataSender, speaker, streamChunk("0")))
}

func TestReceiveIsDeniedOutOfThePatterns(t *testing.T) {
	d := NewDataPermissions()
	moderator := topicGrants(moderatorTopics)
	speaker := topicGrants(speakerTopics)

	require.True(t, d.CanReceiveDataPacket(moderator, userPacket("chat.moderators.message")))
	require.False(t, d.CanReceiveDataPacket(speaker, userPacket("chat.moderators.message")))
	require.True(t, d.CanReceiveDataPacket(speaker, userPacket("chat.all.message")))
	require.False(t, d.CanReceiveDataPacket(speaker, userPacket("lk.transcription")))
	require.False(t, d.CanReceiveDataPacket(topicGrants(`{"publish":["chat.all.*"]}`), userPacket("chat.all.message")))
	require.True(t, d.CanReceiveDataPacket(topicGrants(noTopics), userPacket("")))

	// a stream of a sender without the attribute is still followed for its receivers
	require.True(t, d.CanPublish(dataSender, unrestrictedGrants(), streamHeader("s", "chat.moderators.message")))
	require.False(t, d.CanReceiveDataPacket(speaker, streamHeader("s", "chat.moderators.message")))
	require.False(t, d.CanReceiveDataPacket(speaker, streamChunk("s")))
	require.True(t, d.CanReceiveDataPacket(moderator, streamChunk("s")))
}

func TestOnlyTheServerSetsTheDataAttributes(t *testing.T) {
	d := NewDataPermissions()
	require.True(t, d.SetsReservedAttributes(map[string]string{DataPermissionsAttribute: moderatorTopics}))
	require.True(t, d.SetsReservedAttributes(map[string]string{"openvidu.data.anything": ""}))
	require.False(t, d.SetsReservedAttributes(map[string]string{"openvidu.agent": "x", "hand": "raised"}))
	require.False(t, d.SetsReservedAttributes(nil))
}

func newDataParticipant(d *DataPermissions, topics string) (*ParticipantImpl, *typesfakes.FakeLocalParticipantListener) {
	p := newParticipantForTest("sender")
	p.params.DataPermissions = d
	p.params.ReceiveFilter = d.ReceiveFilter()
	if topics != "" {
		p.SetAttributes(map[string]string{DataPermissionsAttribute: topics})
	}
	return p, p.params.ParticipantListener.(*typesfakes.FakeLocalParticipantListener)
}

func TestParticipantForwardsOnlyTheTopicsItCanPublish(t *testing.T) {
	d := NewDataPermissions()
	p, listener := newDataParticipant(d, speakerTopics)

	p.handleReceivedDataMessage(livekit.DataPacket_RELIABLE, userPacket("chat.all.message"))
	require.Equal(t, 1, listener.OnDataMessageCallCount())

	p.handleReceivedDataMessage(livekit.DataPacket_RELIABLE, userPacket("chat.moderators.message"))
	require.Equal(t, 1, listener.OnDataMessageCallCount())

	// the stream of a header the participant could not publish
	require.False(t, d.CanPublish(p.ID(), p.ClaimGrants(), streamHeader("s", "chat.moderators.message")))
	p.handleReceivedDataMessage(livekit.DataPacket_RELIABLE, streamChunk("s"))
	p.handleReceivedDataMessage(livekit.DataPacket_RELIABLE, streamTrailer("s"))
	require.Equal(t, 1, listener.OnDataMessageCallCount())
	require.Zero(t, openStreams(d, p.ID()))

	// a promotion takes effect on the next packet
	p.SetAttributes(map[string]string{DataPermissionsAttribute: moderatorTopics})
	p.handleReceivedDataMessage(livekit.DataPacket_RELIABLE, userPacket("chat.moderators.message"))
	require.Equal(t, 2, listener.OnDataMessageCallCount())

	// and so does removing the attribute
	p.SetAttributes(map[string]string{DataPermissionsAttribute: ""})
	p.handleReceivedDataMessage(livekit.DataPacket_RELIABLE, userPacket("whiteboard"))
	require.Equal(t, 3, listener.OnDataMessageCallCount())
}

func TestParticipantWithoutTheAttributeForwardsEverything(t *testing.T) {
	p, listener := newDataParticipant(NewDataPermissions(), "")

	p.handleReceivedDataMessage(livekit.DataPacket_RELIABLE, userPacket("chat.moderators.message"))
	require.Equal(t, 1, listener.OnDataMessageCallCount())
	require.True(t, p.CanReceiveDataPacket(userPacket("chat.moderators.message")))
}

func TestParticipantReceivesOnlyTheTopicsItSubscribes(t *testing.T) {
	p, _ := newDataParticipant(NewDataPermissions(), speakerTopics)
	require.True(t, p.CanReceiveDataPacket(userPacket("chat.all.message")))
	require.False(t, p.CanReceiveDataPacket(userPacket("chat.moderators.message")))

	p.SetAttributes(map[string]string{DataPermissionsAttribute: moderatorTopics})
	require.True(t, p.CanReceiveDataPacket(userPacket("chat.moderators.message")))
}

func TestParticipantCannotSetItsOwnTopics(t *testing.T) {
	p, _ := newDataParticipant(NewDataPermissions(), speakerTopics)
	grants := p.ClaimGrants().Clone()
	grants.Video.SetCanUpdateOwnMetadata(true)
	p.grants.Store(grants)

	require.Error(t, p.UpdateMetadata(&livekit.UpdateParticipantMetadata{
		Attributes: map[string]string{DataPermissionsAttribute: moderatorTopics},
	}, false))
	require.Equal(t, speakerTopics, p.ClaimGrants().Attributes[DataPermissionsAttribute])

	// nor remove them
	require.Error(t, p.UpdateMetadata(&livekit.UpdateParticipantMetadata{
		Attributes: map[string]string{DataPermissionsAttribute: ""},
	}, false))
	require.Equal(t, speakerTopics, p.ClaimGrants().Attributes[DataPermissionsAttribute])

	require.NoError(t, p.UpdateMetadata(&livekit.UpdateParticipantMetadata{
		Attributes: map[string]string{"hand": "raised"},
	}, false))

	require.NoError(t, p.UpdateMetadata(&livekit.UpdateParticipantMetadata{
		Attributes: map[string]string{DataPermissionsAttribute: moderatorTopics},
	}, true))
	require.Equal(t, moderatorTopics, p.ClaimGrants().Attributes[DataPermissionsAttribute])
}

func TestClosingAParticipantForgetsItsStreams(t *testing.T) {
	d := NewDataPermissions()
	p, _ := newDataParticipant(d, speakerTopics)
	require.True(t, d.CanPublish(p.ID(), p.ClaimGrants(), streamHeader("s", "chat.all.message")))
	require.Equal(t, 1, openStreams(d, p.ID()))

	require.NoError(t, p.Close(false, types.ParticipantCloseReasonNone, false))
	require.Zero(t, openStreams(d, p.ID()))
}

func TestParticipantPublishesOnlyTheDataTracksOfItsTopics(t *testing.T) {
	for _, test := range []struct {
		name, topics, track string
		published           bool
	}{
		{"granted", speakerTopics, "chat.all.typing", true},
		{"denied", speakerTopics, "chat.moderators.typing", false},
		{"denied to a reader", readerTopics, "chat.all.typing", false},
		{"without the attribute", "", "chat.moderators.typing", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, _ := newDataParticipant(NewDataPermissions(), test.topics)
			p.params.EnableDataTracks = true
			sink := p.params.Sink.(*routingfakes.FakeMessageSink)
			sent := sink.WriteMessageCallCount()

			p.HandlePublishDataTrackRequest(&livekit.PublishDataTrackRequest{PubHandle: 1, Name: test.track})

			if test.published {
				require.NotNil(t, p.UpDataTrackManager.GetPublishedDataTrack(1))
				return
			}
			require.Empty(t, p.UpDataTrackManager.GetPublishedDataTracks())
			require.Equal(t, livekit.RequestResponse_NOT_ALLOWED, lastRequestResponse(t, sink, sent).Reason)
		})
	}
}

func TestDataTrackFramesFollowThePermissionsOfBothSides(t *testing.T) {
	d := NewDataPermissions()
	p, _ := newDataParticipant(d, moderatorTopics)
	p.params.EnableDataTracks = true
	p.HandlePublishDataTrackRequest(&livekit.PublishDataTrackRequest{PubHandle: 1, Name: "chat.moderators.typing"})

	subscribe := func(id livekit.ParticipantID, topics string) (*typesfakes.FakeLocalParticipant, *typesfakes.FakeDataTrackTransport) {
		sub := newTestDataTrackSubscriber(id, livekit.ParticipantIdentity(id), false)
		transport := &typesfakes.FakeDataTrackTransport{}
		sub.GetDataTrackTransportReturns(transport)
		sub.ClaimGrantsReturns(topicGrants(topics))
		_, err := p.UpDataTrackManager.GetPublishedDataTrack(1).AddSubscriber(sub)
		require.NoError(t, err)
		return sub, transport
	}
	_, moderator := subscribe("PA_moderator", moderatorTopics)
	promoted, speaker := subscribe("PA_speaker", speakerTopics)

	frame, err := (&datatrack.Packet{Header: datatrack.Header{Handle: 1}, Payload: []byte("hi")}).Marshal()
	require.NoError(t, err)

	p.onReceivedDataTrackMessage(frame, 0)
	require.Equal(t, 1, moderator.SendDataTrackMessageCallCount())
	require.Zero(t, speaker.SendDataTrackMessageCallCount())

	// a promotion of the subscriber takes effect on the next frame
	promoted.ClaimGrantsReturns(topicGrants(moderatorTopics))
	p.onReceivedDataTrackMessage(frame, 0)
	require.Equal(t, 2, moderator.SendDataTrackMessageCallCount())
	require.Equal(t, 1, speaker.SendDataTrackMessageCallCount())

	// and so does revoking the topic of the publisher
	p.SetAttributes(map[string]string{DataPermissionsAttribute: speakerTopics})
	p.onReceivedDataTrackMessage(frame, 0)
	require.Equal(t, 2, moderator.SendDataTrackMessageCallCount())
	require.Equal(t, 1, speaker.SendDataTrackMessageCallCount())
}

// END OPENVIDU BLOCK

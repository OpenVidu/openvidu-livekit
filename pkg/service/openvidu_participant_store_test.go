// BEGIN OPENVIDU BLOCK

package service_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/livekit/mediatransportutil/pkg/rtcconfig"
	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/utils"
	"github.com/livekit/psrpc"

	"github.com/livekit/livekit-server/pkg/config"
	"github.com/livekit/livekit-server/pkg/routing"
	"github.com/livekit/livekit-server/pkg/routing/routingfakes"
	"github.com/livekit/livekit-server/pkg/rtc/types"
	"github.com/livekit/livekit-server/pkg/service"
	"github.com/livekit/livekit-server/pkg/telemetry/telemetryfakes"
)

// slowStore calls beforeWrite right before each write of a participant, which may take its time there. The same state can be
// written more than once: the end of the join also stores the participant, from its own goroutine.
type slowStore struct {
	*service.LocalStore
	beforeWrite func(*livekit.ParticipantInfo)
}

func (s *slowStore) StoreParticipant(ctx context.Context, room livekit.RoomName, p *livekit.ParticipantInfo) error {
	s.beforeWrite(p)
	return s.LocalStore.StoreParticipant(ctx, room, p)
}

// joinWithStore starts the session of a participant in a server with that store.
func joinWithStore(t *testing.T, store *slowStore) types.LocalParticipant {
	conf, err := config.NewConfig("", true, nil, nil)
	require.NoError(t, err)
	// no fixed RTC ports, so that the test does not bind the defaults
	conf.RTC.TCPPort = 0
	conf.RTC.UDPPort = rtcconfig.PortRange{}
	conf.Keys = map[string]string{"key": "a secret of at least 32 characters"}

	node, err := routing.NewLocalNode(conf)
	require.NoError(t, err)
	router := &routingfakes.FakeRouter{}
	router.GetNodeForRoomReturns(node.Clone(), nil)
	allocator, err := service.NewRoomAllocator(conf, router, store)
	require.NoError(t, err)
	rm, err := service.NewLocalRoomManager(conf, store, node, router, allocator, &telemetryfakes.FakeTelemetryService{}, nil, store.LocalStore,
		nil, utils.NewDefaultTimedVersionGenerator(), nil, psrpc.NewLocalMessageBus(), nil)
	require.NoError(t, err)
	t.Cleanup(rm.Stop)

	require.NoError(t, rm.StartSession(t.Context(), routing.ParticipantInit{
		Identity:   "alice",
		APIKey:     "key",
		Grants:     &auth.ClaimGrants{Identity: "alice", Video: &auth.VideoGrant{RoomJoin: true, Room: "room"}},
		Client:     &livekit.ClientInfo{Sdk: livekit.ClientInfo_JS, Protocol: 16},
		CreateRoom: &livekit.CreateRoomRequest{Name: "room"},
	}, &routingfakes.FakeMessageSource{}, &routingfakes.FakeMessageSink{}, false))
	participant := rm.GetRoom(t.Context(), "room").GetParticipant("alice")
	require.NotNil(t, participant)
	return participant
}

func TestStoreKeepsTheLastStateOfAParticipant(t *testing.T) {
	first, second := make(chan struct{}), make(chan struct{})
	firstWritten, secondWritten := sync.OnceFunc(func() { close(first) }), sync.OnceFunc(func() { close(second) })
	store := &slowStore{LocalStore: service.NewLocalStore()}
	store.beforeWrite = func(p *livekit.ParticipantInfo) {
		switch p.Metadata {
		case "first":
			firstWritten()
			// the write of the second change overtakes this one, if it can
			select {
			case <-second:
				time.Sleep(50 * time.Millisecond)
			case <-time.After(500 * time.Millisecond):
			}
		case "second":
			secondWritten()
		}
	}
	participant := joinWithStore(t, store)

	var changes sync.WaitGroup
	changes.Go(func() { participant.SetMetadata("first") })
	<-first
	changes.Go(func() { participant.SetMetadata("second") })
	changes.Wait()

	stored, err := store.LoadParticipant(t.Context(), "room", "alice")
	require.NoError(t, err)
	require.Equal(t, "second", stored.Metadata)
}

func TestStoreKeepsNoParticipantThatLeft(t *testing.T) {
	writing, left := make(chan struct{}), make(chan struct{})
	lastWordsWritten := sync.OnceFunc(func() { close(writing) })
	store := &slowStore{LocalStore: service.NewLocalStore()}
	store.beforeWrite = func(p *livekit.ParticipantInfo) {
		if p.Metadata == "last words" {
			lastWordsWritten()
			// the participant leaves, and is deleted, if it can be
			select {
			case <-left:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	participant := joinWithStore(t, store)

	var changes sync.WaitGroup
	changes.Go(func() { participant.SetMetadata("last words") })
	<-writing
	require.NoError(t, participant.Close(true, types.ParticipantCloseReasonClientRequestLeave, false))
	close(left)
	changes.Wait()

	participants, err := store.ListParticipants(t.Context(), "room")
	require.NoError(t, err)
	require.Empty(t, participants)
}

// END OPENVIDU BLOCK

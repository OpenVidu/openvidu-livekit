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

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	"github.com/livekit/protocol/rpc"
	"github.com/livekit/protocol/rpc/rpcfakes"
	"github.com/livekit/psrpc"
	"github.com/livekit/psrpc/pkg/bus/redisbus"
	"github.com/stretchr/testify/require"

	"github.com/livekit/livekit-server/pkg/config"
	"github.com/livekit/livekit-server/pkg/routing/routingfakes"
	"github.com/livekit/livekit-server/pkg/service"
)

// closingRoomServer is the RPC server of a room as RoomManager uses it: closing the room first ends the server, and
// then deletes what Redis has of the room, which takes as long as Redis does.
type closingRoomServer struct {
	rpc.UnimplementedRoomServer
	kill  func()
	store *service.RedisStore
	redis time.Duration
}

func (s *closingRoomServer) DeleteRoom(ctx context.Context, req *livekit.DeleteRoomRequest) (*livekit.DeleteRoomResponse, error) {
	s.kill()
	time.Sleep(s.redis)
	return &livekit.DeleteRoomResponse{}, s.store.DeleteRoom(context.Background(), livekit.RoomName(req.Room))
}

// DeleteRoom over the Redis bus OpenVidu runs on, with the psrpc client the server builds. The cases take 3 to 5 s, so
// they have a Redis of their own: test/ flushes the Redis the packages share whenever one of its multi-node tests ends.
func TestDeleteRoomOverRedisWhenNobodyAnswers(t *testing.T) {
	rc := redisClientDocker(t)
	rs := service.NewRedisStore(rc)
	bus := redisbus.New(rc)
	client, err := rpc.NewTypedRoomClient(rpc.NewClientParams(rpc.DefaultPSRPCConfig, bus, logger.GetLogger(), nil))
	require.NoError(t, err)
	ctx := service.WithGrants(context.Background(), &auth.ClaimGrants{Video: &auth.VideoGrant{RoomCreate: true}}, "")

	// newService stores the room and returns the service that has to delete it. onItsWay runs right before the request
	// leaves for the node of the room.
	newService := func(t *testing.T, room string, onItsWay func()) *service.RoomService {
		require.NoError(t, rs.StoreRoom(ctx, &livekit.Room{Name: room, Sid: "RM_" + room}, &livekit.RoomInternal{}))
		router := &routingfakes.FakeRouter{}
		router.CreateRoomStub = func(_ context.Context, req *livekit.CreateRoomRequest) (*livekit.Room, error) {
			onItsWay()
			return &livekit.Room{Name: req.Name, Sid: "RM_" + req.Name}, nil
		}
		svc, err := service.NewRoomService(config.LimitConfig{}, config.APIConfig{}, router, nil, rs, nil,
			rpc.NewTopicFormatter(), client, &rpcfakes.FakeTypedParticipantClient{}, service.NilRevokeTokenClient{})
		require.NoError(t, err)
		return svc
	}

	t.Run("the room closes by itself while the request is on its way", func(t *testing.T) {
		t.Parallel()
		svc := newService(t, "idle", func() { require.NoError(t, rs.DeleteRoom(ctx, "idle")) })

		_, err := svc.DeleteRoom(ctx, &livekit.DeleteRoomRequest{Room: "idle"})
		require.NoError(t, err)
	})

	t.Run("closing the room takes longer than the first attempt waits", func(t *testing.T) {
		t.Parallel()
		room := &closingRoomServer{store: rs, redis: rpc.DefaultPSRPCConfig.Timeout + 400*time.Millisecond}
		server, err := rpc.NewTypedRoomServer(room, bus)
		require.NoError(t, err)
		room.kill = server.Kill
		require.NoError(t, server.RegisterAllRoomTopics(rpc.FormatRoomTopic("slow")))
		svc := newService(t, "slow", func() {})

		_, err = svc.DeleteRoom(ctx, &livekit.DeleteRoomRequest{Room: "slow"})
		require.NoError(t, err)
		exists, err := rs.RoomExists(ctx, "slow")
		require.NoError(t, err)
		require.False(t, exists)
	})

	t.Run("the room is still there", func(t *testing.T) {
		t.Parallel()
		svc := newService(t, "alive", func() {})

		_, err := svc.DeleteRoom(ctx, &livekit.DeleteRoomRequest{Room: "alive"})
		require.ErrorIs(t, err, psrpc.ErrNoResponse)
		exists, err := rs.RoomExists(ctx, "alive")
		require.NoError(t, err)
		require.True(t, exists)
	})
}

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
	"errors"
	"testing"
	"time"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	"github.com/livekit/protocol/rpc"
	"github.com/livekit/psrpc"
	"github.com/livekit/psrpc/pkg/bus/redisbus"
	"github.com/stretchr/testify/require"
	"github.com/twitchtv/twirp"

	"github.com/livekit/livekit-server/pkg/service"
	"github.com/livekit/livekit-server/pkg/telemetry/telemetryfakes"
)

// The operator's way out of an egress whose handler died without reporting its end, over the Redis bus OpenVidu
// runs on and with the psrpc client the server builds: no handler is subscribed for the egress, as after a crash of
// the egress service. On that bus psrpc cannot tell that nothing received the stop: it gives up after its retries
// with a plain ErrNoResponse, never with the NoSubscriberError that only the NATS broker lets it report.
// It takes about 12 s, so it has a Redis of its own: test/ flushes the Redis the packages share whenever one of its
// multi-node tests ends, which deleted the egress of this test midway in CI ("egress does not exist").
func TestStopEgressOverRedisMarksLostAnEgressNoHandlerAnswersFor(t *testing.T) {
	ctx := context.Background()
	rc := redisClientDocker(t)
	rs := service.NewRedisStore(rc)
	bus := redisbus.New(rc)
	io, err := service.NewIOInfoService(bus, rs, rs, rs, &telemetryfakes.FakeTelemetryService{})
	require.NoError(t, err)
	client, err := rpc.NewEgressClient(rpc.NewClientParams(rpc.DefaultPSRPCConfig, bus, logger.GetLogger(), nil))
	require.NoError(t, err)
	svc := service.NewEgressService(client, service.NewEgressLauncher(client, io, rs), io, nil)

	egressID := "EG_lost_" + t.Name()
	require.NoError(t, rs.StoreEgress(ctx, &livekit.EgressInfo{
		EgressId: egressID, RoomName: "room", RoomId: "RM_room", Status: livekit.EgressStatus_EGRESS_ACTIVE,
	}))
	recording := service.WithGrants(ctx, &auth.ClaimGrants{Video: &auth.VideoGrant{RoomRecord: true}}, "")

	_, err = client.StopEgress(ctx, egressID, &livekit.StopEgressRequest{EgressId: egressID})
	var nse *psrpc.NoSubscriberError
	require.ErrorIs(t, err, psrpc.ErrNoResponse)
	require.False(t, errors.As(err, &nse), "the Redis bus does not report a request that nothing received")

	stopped, err := svc.StopEgress(recording, &livekit.StopEgressRequest{EgressId: egressID})
	require.NoError(t, err)
	require.Equal(t, livekit.EgressStatus_EGRESS_FAILED, stopped.Status)
	require.Equal(t, "egress lost: no egress handler answers for it", stopped.Error)
	stored, err := rs.LoadEgress(ctx, egressID)
	require.NoError(t, err)
	require.Equal(t, livekit.EgressStatus_EGRESS_FAILED, stored.Status)
	require.Equal(t, stopped.EndedAt, stored.EndedAt)

	// It has ended, so asking again is refused and leaves its end as it is.
	_, err = svc.StopEgress(recording, &livekit.StopEgressRequest{EgressId: egressID})
	var terr twirp.Error
	require.ErrorAs(t, err, &terr)
	require.Equal(t, twirp.FailedPrecondition, terr.Code())
	unchanged, err := rs.LoadEgress(ctx, egressID)
	require.NoError(t, err)
	require.Equal(t, stored.EndedAt, unchanged.EndedAt)
}

// stoppableEgress is an egress handler that answers the stop request.
type stoppableEgress struct {
	rpc.UnimplementedEgressHandlerServer
}

func (stoppableEgress) StopEgress(_ context.Context, req *livekit.StopEgressRequest) (*livekit.EgressInfo, error) {
	return &livekit.EgressInfo{EgressId: req.EgressId, Status: livekit.EgressStatus_EGRESS_ENDING}, nil
}

// A live egress whose handler receives nothing for longer than psrpc waits for it, as in a stall of its host: the stop
// sent once more reaches it, and it is not marked lost while it goes on recording.
func TestStopEgressOverRedisReachesAHandlerThatMissedTheFirstStop(t *testing.T) {
	ctx := context.Background()
	rc := redisClientDocker(t)
	rs := service.NewRedisStore(rc)
	bus := redisbus.New(rc)
	io, err := service.NewIOInfoService(bus, rs, rs, rs, &telemetryfakes.FakeTelemetryService{})
	require.NoError(t, err)
	client, err := rpc.NewEgressClient(rpc.NewClientParams(rpc.DefaultPSRPCConfig, bus, logger.GetLogger(), nil))
	require.NoError(t, err)
	svc := service.NewEgressService(client, service.NewEgressLauncher(client, io, rs), io, nil)

	egressID := "EG_stalled_" + t.Name()
	require.NoError(t, rs.StoreEgress(ctx, &livekit.EgressInfo{
		EgressId: egressID, RoomName: "room", RoomId: "RM_room", Status: livekit.EgressStatus_EGRESS_ACTIVE,
	}))
	handler, err := rpc.NewEgressHandlerServer(stoppableEgress{}, bus)
	require.NoError(t, err)
	t.Cleanup(handler.Shutdown)
	// psrpc gives the first stop up after about 3 s
	back := time.AfterFunc(3500*time.Millisecond, func() { _ = handler.RegisterStopEgressTopic(egressID) })
	t.Cleanup(func() { back.Stop() })

	recording := service.WithGrants(ctx, &auth.ClaimGrants{Video: &auth.VideoGrant{RoomRecord: true}}, "")
	stopped, err := svc.StopEgress(recording, &livekit.StopEgressRequest{EgressId: egressID})
	require.NoError(t, err)
	require.Equal(t, livekit.EgressStatus_EGRESS_ENDING, stopped.Status, "the answer of its handler")
	stored, err := rs.LoadEgress(ctx, egressID)
	require.NoError(t, err)
	require.Equal(t, livekit.EgressStatus_EGRESS_ACTIVE, stored.Status, "the handler reports its end itself")
}

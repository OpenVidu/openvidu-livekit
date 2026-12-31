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

//go:build integration

package schema_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/livekit/livekit-server/openvidu/analytics/schema"
	"github.com/livekit/livekit-server/openvidu/analytics/testutil"
)

// A replica set that has just restarted refuses logins with KeyNotFound until it loads its signing keys. The driver
// empties its pool at each one, and what it returns to the writes that were waiting for a connection has to be
// transient too, or the analytics of an outage of MongoDB are dropped when it comes back.
func TestRefusedLoginsAreTransient(t *testing.T) {
	skipOnExternalServer(t)
	ctx := context.Background()
	client, uri := testutil.StartMongoWithURI(t)
	createUser := bson.D{{Key: "createUser", Value: "writer"}, {Key: "pwd", Value: "writer"}, {Key: "roles", Value: bson.A{"root"}}}
	require.NoError(t, client.Database("admin").RunCommand(ctx, createUser).Err())
	auth := options.Credential{Username: "writer", Password: "writer"}

	var mu sync.Mutex
	poolCleared := 0
	for round := 0; round < 50 && poolCleared < 5; round++ {
		require.NoError(t, client.Database("admin").RunCommand(ctx, bson.D{
			{Key: "configureFailPoint", Value: "failCommand"},
			{Key: "mode", Value: bson.D{{Key: "times", Value: 2 + round%3}}},
			{Key: "data", Value: bson.D{
				{Key: "failCommands", Value: bson.A{"saslStart", "saslContinue"}},
				{Key: "errorCode", Value: 211}, // KeyNotFound
			}},
		}).Err())
		writer, err := mongo.Connect(options.Client().ApplyURI(uri).SetAuth(auth))
		require.NoError(t, err)
		var writes sync.WaitGroup
		for range 8 {
			writes.Go(func() {
				writeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				_, err := writer.Database("refused_logins").Collection("writes").InsertOne(writeCtx, bson.D{})
				if err == nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if strings.HasPrefix(err.Error(), "connection pool") {
					poolCleared++
				}
				if !schema.IsTransient(err) {
					t.Errorf("not transient: %T %v", err, err)
				}
			})
		}
		writes.Wait()
		require.NoError(t, writer.Disconnect(ctx))
		require.False(t, t.Failed())
	}
	require.NotZero(t, poolCleared, "no write was waiting for a connection when the pool was emptied")
}

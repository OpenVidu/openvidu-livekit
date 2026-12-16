// BEGIN OPENVIDU BLOCK
package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/logger"

	"github.com/livekit/livekit-server/pkg/config"
	"github.com/livekit/livekit-server/pkg/rtc"
)

func TestConnectWithReservedAttributes(t *testing.T) {
	const fromToken = `{"publish":["chat.all.*"],"subscribe":["chat.all.*"]}`

	connect := func(attributes map[string]string) (ValidateConnectRequestResult, int, error) {
		grant := grantWith(func(g *auth.ClaimGrants) {
			g.Video.SetCanUpdateOwnMetadata(true)
			g.Attributes = map[string]string{rtc.DataPermissionsAttribute: fromToken}
		})()
		return ValidateConnectRequest(logger.GetLogger(), grantRequest(grant), config.LimitConfig{},
			ValidateConnectRequestParams{attributes: attributes}, nil, stubRoomAllocator{})
	}

	t.Run("a client cannot replace the data permissions of its token", func(t *testing.T) {
		_, code, err := connect(map[string]string{rtc.DataPermissionsAttribute: `{"publish":["*"],"subscribe":["*"]}`})
		require.ErrorIs(t, err, rtc.ErrPermissionDenied)
		require.Equal(t, http.StatusUnauthorized, code)
	})

	t.Run("a client cannot set another attribute of the prefix", func(t *testing.T) {
		_, _, err := connect(map[string]string{"openvidu.data.other": "value"})
		require.ErrorIs(t, err, rtc.ErrPermissionDenied)
	})

	t.Run("a client sets its own attributes beside those of its token", func(t *testing.T) {
		res, _, err := connect(map[string]string{"color": "blue"})
		require.NoError(t, err)
		require.Equal(t, map[string]string{"color": "blue", rtc.DataPermissionsAttribute: fromToken}, res.grants.Attributes)
	})
}

// END OPENVIDU BLOCK

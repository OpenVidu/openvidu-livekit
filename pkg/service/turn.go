// Copyright 2023 LiveKit, Inc.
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

package service

import (
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jxskiss/base62"
	"github.com/pion/stun/v4"
	"github.com/pion/turn/v5"
	"github.com/pires/go-proxyproto"
	"github.com/pkg/errors"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	"github.com/livekit/protocol/logger/pionlogger"

	// BEGIN OPENVIDU BLOCK
	"github.com/livekit/mediatransportutil/pkg/rtcconfig"
	"github.com/redis/go-redis/v9"

	// END OPENVIDU BLOCK

	"github.com/livekit/livekit-server/pkg/config"
	"github.com/livekit/livekit-server/pkg/telemetry"
	"github.com/livekit/livekit-server/pkg/telemetry/prometheus"
)

const (
	LivekitRealm = "livekit"

	allocateRetries = 50
)

var ErrExpired = errors.New("expired")

// parsePeerCIDRs compiles a list of CIDR strings, failing with a field-specific
// error on any invalid entry so a malformed peer policy is never silently ignored.
func parsePeerCIDRs(field string, cidrs []string) ([]*net.IPNet, error) {
	parsed := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, ipnet, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q in %s: %w", cidr, field, err)
		}
		parsed = append(parsed, ipnet)
	}
	return parsed, nil
}

// hasIPv6BindAddress reports whether any TURN bind address is IPv6, the only
// kind that can open an IPv6 relay. It classifies addresses the same way
// NewTurnServer picks the node IP for each one.
func hasIPv6BindAddress(addrs []string) bool {
	for _, addr := range addrs {
		if net.ParseIP(addr).To4() == nil {
			return true
		}
	}
	return false
}

// BEGIN OPENVIDU BLOCK — added rc parameter for TURNSecurity
func NewTurnServer(conf *config.Config, authHandler turn.AuthHandler, standalone bool, rc redis.UniversalClient) (*turn.Server, error) {
	// END OPENVIDU BLOCK
	turnConf := conf.TURN

	// BEGIN OPENVIDU BLOCK
	relayAddress, err := resolveTURNRelayAddress(conf)
	if err != nil {
		return nil, err
	}
	conf.ResolvedRelayAddress = relayAddress
	logger.Infow("TURN relay address configured", "relayAddress", conf.ResolvedRelayAddress)
	// END OPENVIDU BLOCK

	if !turnConf.Enabled {
		return nil, nil
	}

	if turnConf.TLSPort <= 0 && turnConf.UDPPort <= 0 {
		return nil, errors.New("invalid TURN ports")
	} else if turnConf.TLSPort > 0 {
		if turnConf.Domain == "" {
			return nil, errors.New("TURN domain required")
		}

		if !IsValidDomain(turnConf.Domain) {
			return nil, errors.New("TURN domain is not correct")
		}
	}

	// parse peer CIDR policies once at startup so a malformed entry fails loudly
	// instead of being silently skipped on every permission decision (fail-open)
	allowRestrictedPeerCIDRs, err := parsePeerCIDRs("turn.allow_restricted_peer_cidrs", turnConf.AllowRestrictedPeerCIDRs)
	if err != nil {
		return nil, err
	}
	denyPeerCIDRs, err := parsePeerCIDRs("turn.deny_peer_cidrs", turnConf.DenyPeerCIDRs)
	if err != nil {
		return nil, err
	}

	serverConfig := turn.ServerConfig{
		Realm:         LivekitRealm,
		AuthHandler:   authHandler,
		LoggerFactory: pionlogger.NewLoggerFactory(logger.GetLogger()),
		// without REQUESTED-ADDRESS-FAMILY, pion picks the relay family from the
		// address the client reached, so an IPv6 client of a dual-stack 0.0.0.0
		// listener would be refused (508) an IPv6 relay that no IPv4 bind address
		// can open. With no IPv6 bind address, keep the RFC 8656 default of IPv4.
		StrictAddressFamily: !hasIPv6BindAddress(turnConf.BindAddresses),
	}

	// cap concurrent relay allocations per participant so one credential cannot
	// exhaust the shared relay-port range (a value <= 0 disables the quota)
	if turnConf.PerUserRelayAllocationLimit > 0 {
		quota := newTURNAllocationQuota(turnConf.PerUserRelayAllocationLimit)
		serverConfig.QuotaHandler = quota.Allow
		serverConfig.EventHandler = quota.eventHandler()
	}

	var permissionBudget *turnPermissionBudget
	if turnConf.PerAllocationPermissionLimit > 0 {
		permissions := newTURNPermissionBudget(turnConf.PerAllocationPermissionLimit)
		allocationEvents := serverConfig.EventHandler
		serverConfig.EventHandler.OnAllocationCreated = func(src, dst net.Addr, protocol, userID, realm string, relay net.Addr, requestedPort int) {
			if allocationEvents.OnAllocationCreated != nil {
				allocationEvents.OnAllocationCreated(src, dst, protocol, userID, realm, relay, requestedPort)
			}
			permissions.OnCreated(src, dst)
		}
		serverConfig.EventHandler.OnAllocationDeleted = func(src, dst net.Addr, protocol, userID, realm string) {
			permissions.OnDeleted(src, dst)
			if allocationEvents.OnAllocationDeleted != nil {
				allocationEvents.OnAllocationDeleted(src, dst, protocol, userID, realm)
			}
		}
		// Checked after the configured address policy, below.
		permissionBudget = permissions
	}

	var logValues []any
	logValues = append(logValues, "turn.relay_range_start", turnConf.RelayPortRangeStart)
	logValues = append(logValues, "turn.relay_range_end", turnConf.RelayPortRangeEnd)
	logValues = append(logValues, "turn.per_user_relay_allocation_limit", turnConf.PerUserRelayAllocationLimit)
	logValues = append(logValues, "turn.per_allocation_permission_limit", turnConf.PerAllocationPermissionLimit)

	// embedded TURN shares the host with the SFU, limit relays to this host to its media ports
	var localIPs map[netip.Addr]struct{}
	var mediaPorts []portRange
	if !standalone {
		localIPs, err = getTURNLocalIPs(&conf.RTC)
		if err != nil {
			return nil, errors.Wrap(err, "could not get local IPs for TURN relay policy")
		}
		mediaPorts = getTURNMediaPorts(&conf.RTC)
	}

	// BEGIN OPENVIDU BLOCK
	// Restrict TURN relay peers to this machine's local IPs and the registered
	// cluster-node IPs (Redis nodes_openvidu). Without this the embedded relay
	// is an open proxy to any public IP for anyone holding valid TURN
	// credentials. TURNSecurity also enforces the AllowRestrictedPeerCIDRs /
	// DenyPeerCIDRs rules parsed above, superseding the inline permission
	// handler. Built once and shared across bind addresses.
	turnSecurity := NewTURNSecurity(conf, rc, allowRestrictedPeerCIDRs, denyPeerCIDRs)
	if !standalone {
		logOpenViduRelayPortPolicy(mediaPorts)
	}
	logOpenViduRFC6062(turnConf.EnableRFC6062, uint16(conf.RTC.ICEPortRangeStart), uint16(conf.RTC.ICEPortRangeEnd))
	// END OPENVIDU BLOCK

	for _, addr := range turnConf.BindAddresses {
		// BEGIN OPENVIDU BLOCK
		// Use the resolved relay address (which may come from explicit config,
		// preferred interface, or NodeIP) instead of per-bind nodeIP, for the bind
		// addresses of its IP family. The others keep the node IP of their family,
		// so a node with an IPv6 bind address still opens IPv6 relays.
		bindIsIPv4 := net.ParseIP(addr).To4() != nil
		effectiveRelayIP := relayAddress
		if ip := net.ParseIP(effectiveRelayIP); ip == nil || (ip.To4() != nil) != bindIsIPv4 {
			if bindIsIPv4 {
				effectiveRelayIP = conf.RTC.NodeIP.V4
			} else {
				effectiveRelayIP = conf.RTC.NodeIP.V6
			}
		}
		if effectiveRelayIP == "" {
			return nil, errors.New("no matching node IP for relay")
		}
		// END OPENVIDU BLOCK

		var relayAddrGen turn.RelayAddressGenerator = &turn.RelayAddressGeneratorPortRange{
			// BEGIN OPENVIDU BLOCK
			RelayAddress: net.ParseIP(effectiveRelayIP),
			// END OPENVIDU BLOCK
			Address:    addr,
			MinPort:    turnConf.RelayPortRangeStart,
			MaxPort:    turnConf.RelayPortRangeEnd,
			MaxRetries: allocateRetries,
		}

		// BEGIN OPENVIDU BLOCK
		// Enforce the cluster-node peer-IP allowlist (plus the configured
		// AllowRestrictedPeerCIDRs / DenyPeerCIDRs rules). This replaces the
		// inline handler, which allows relaying to any public IP. The permission
		// budget is still checked last, as the inline handler does.
		openviduPermissionHandler := turnSecurity.PermissionHandler()
		permissionHandler := func(clientAddr net.Addr, peerIP net.IP) bool {
			return openviduPermissionHandler(clientAddr, peerIP) && (permissionBudget == nil || permissionBudget.Allow(clientAddr, peerIP))
		}
		// END OPENVIDU BLOCK

		relayAddrGen = newNoBroadcastRelayAddressGenerator(relayAddrGen)
		// BEGIN OPENVIDU BLOCK
		// In place of upstream's newRejectTCPRelayAddressGenerator: RFC 6062 TCP relays stay an opt-in (turn.enable_rfc6062).
		relayAddrGen = newOpenViduTCPRelayAddrGen(relayAddrGen, uint16(conf.RTC.ICEPortRangeStart), uint16(conf.RTC.ICEPortRangeEnd), turnConf.EnableRFC6062)
		// END OPENVIDU BLOCK
		if standalone {
			relayAddrGen = telemetry.NewRelayAddressGenerator(relayAddrGen)
		} else {
			relayAddrGen = newTURNRelayPolicy(relayAddrGen, localIPs, mediaPorts)
			// BEGIN OPENVIDU BLOCK
			// The media-port limit also for the other cluster nodes TURNSecurity lets the relay reach.
			relayAddrGen = newOpenViduRelayPortPolicy(relayAddrGen, mediaPorts)
			// END OPENVIDU BLOCK
		}

		if turnConf.TLSPort > 0 {
			listener, err := newTURNTCPListener(turnConf, net.JoinHostPort(addr, strconv.Itoa(turnConf.TLSPort)))
			if err != nil {
				return nil, err
			}
			if standalone {
				listener = telemetry.NewListener(listener)
			}

			listenerConfig := turn.ListenerConfig{
				Listener:              listener,
				RelayAddressGenerator: relayAddrGen,
				PermissionHandler:     permissionHandler,
			}
			serverConfig.ListenerConfigs = append(serverConfig.ListenerConfigs, listenerConfig)

			logValues = append(logValues, "turn.portTLS", turnConf.TLSPort, "turn.externalTLS", turnConf.ExternalTLS, "turn.proxyProtocol", turnConf.ProxyProtocol)
		}

		if turnConf.UDPPort > 0 {
			udpListener, err := net.ListenPacket("udp", net.JoinHostPort(addr, strconv.Itoa(turnConf.UDPPort)))
			if err != nil {
				return nil, errors.Wrap(err, "could not listen on TURN UDP port")
			}

			if standalone {
				udpListener = telemetry.NewPacketConn(udpListener, prometheus.Incoming)
			}

			packetConfig := turn.PacketConnConfig{
				PacketConn:            udpListener,
				RelayAddressGenerator: relayAddrGen,
				PermissionHandler:     permissionHandler,
			}
			serverConfig.PacketConnConfigs = append(serverConfig.PacketConnConfigs, packetConfig)
			logValues = append(logValues, "turn.portUDP", turnConf.UDPPort)
		}
	}

	logger.Infow("Starting TURN server", logValues...)
	return turn.NewServer(serverConfig)
}

// newTURNTCPListener returns the TCP listener for TURN/TLS. The PROXY protocol
// header, when enabled, is read before TLS so the client address is known to
// the TLS layer and to TURN regardless of who terminates TLS.
func newTURNTCPListener(turnConf config.TURNConfig, address string) (net.Listener, error) {
	var tlsConfig *tls.Config
	if !turnConf.ExternalTLS {
		cert, err := tls.LoadX509KeyPair(turnConf.CertFile, turnConf.KeyFile)
		if err != nil {
			return nil, errors.Wrap(err, "TURN tls cert required")
		}
		tlsConfig = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
	}

	var proxyPolicy proxyproto.ConnPolicyFunc
	if turnConf.ProxyProtocol {
		trusted, err := parsePeerCIDRs("turn.proxy_protocol_trusted_cidrs", turnConf.ProxyProtocolTrustedCIDRs)
		if err != nil {
			return nil, err
		}
		if len(trusted) == 0 {
			return nil, errors.New("turn.proxy_protocol requires at least one entry in turn.proxy_protocol_trusted_cidrs")
		}
		proxyPolicy = proxyProtocolPolicy(trusted)
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, errors.Wrap(err, "could not listen on TURN TCP port")
	}
	// BEGIN OPENVIDU BLOCK — drop TURN TCP connections idle in both directions.
	// Wrapped innermost (raw TCP) so it also bounds a stalled TLS handshake and
	// the PROXY-protocol header read.
	if turnConf.TCPConnectionIdleTimeoutSeconds > 0 {
		listener = idleTimeoutListener{
			Listener: listener,
			timeout:  time.Duration(turnConf.TCPConnectionIdleTimeoutSeconds) * time.Second,
		}
	}
	// END OPENVIDU BLOCK
	if proxyPolicy != nil {
		listener = &proxyproto.Listener{Listener: listener, ConnPolicy: proxyPolicy}
	}
	if tlsConfig != nil {
		listener = tls.NewListener(listener, tlsConfig)
	}
	return listener, nil
}

// proxyProtocolPolicy requires the PROXY header from trusted proxies and closes
// every other connection, so the header cannot be forged by a direct client.
func proxyProtocolPolicy(trusted []*net.IPNet) proxyproto.ConnPolicyFunc {
	return func(opts proxyproto.ConnPolicyOptions) (proxyproto.Policy, error) {
		tcpAddr, ok := opts.Upstream.(*net.TCPAddr)
		if !ok {
			return proxyproto.REJECT, fmt.Errorf("%w: unexpected address %v", proxyproto.ErrInvalidUpstream, opts.Upstream)
		}
		for _, ipnet := range trusted {
			if ipnet.Contains(tcpAddr.IP) {
				return proxyproto.REQUIRE, nil
			}
		}
		// wrapping ErrInvalidUpstream closes this connection and keeps the listener accepting
		return proxyproto.REJECT, fmt.Errorf("%w: %s is not a trusted proxy", proxyproto.ErrInvalidUpstream, tcpAddr.IP)
	}
}

// BEGIN OPENVIDU BLOCK
func resolveTURNRelayAddress(conf *config.Config) (string, error) {
	if conf.TURN.RelayAddress != "" {
		return conf.TURN.RelayAddress, nil
	}
	if !conf.PubliclyReachable {
		var preferredInterfaces []string
		if conf.TURN.RelayPreferredInterface != "" {
			preferredInterfaces = []string{conf.TURN.RelayPreferredInterface}
		}
		var ifFilter func(string) bool
		if len(preferredInterfaces) > 0 {
			ifFilter = func(name string) bool {
				for _, iface := range preferredInterfaces {
					if name == iface {
						return true
					}
				}
				return false
			}
		}
		localIPs, err := rtcconfig.GetLocalIPAddresses(false, false, ifFilter, nil)
		if err != nil {
			return "", errors.Wrap(err, "could not get local IP addresses for TURN relay")
		}
		if len(localIPs) > 0 {
			logger.Infow("Using first local IP as TURN relay address",
				"relayAddress", localIPs[0],
				"preferredInterface", conf.TURN.RelayPreferredInterface,
			)
			return localIPs[0], nil
		}
	}
	return conf.RTC.NodeIP.PrimaryIP(), nil
}

// END OPENVIDU BLOCK

func getTURNAuthHandlerFunc(handler *TURNAuthHandler) turn.AuthHandler {
	return handler.HandleAuth
}

type TURNAuthHandler struct {
	keyProvider auth.KeyProvider
}

func NewTURNAuthHandler(keyProvider auth.KeyProvider) *TURNAuthHandler {
	return &TURNAuthHandler{
		keyProvider: keyProvider,
	}
}

// turnQuotaPrincipal is stable across reconnects and new participant SIDs. The
// credential remains an opaque signed three-field username, so existing TURN
// nodes can authenticate it without a protocol migration. Length prefixes keep
// different room/identity tuples distinct even if they contain separators.
func turnQuotaPrincipal(apiKey string, room livekit.RoomName, identity livekit.ParticipantIdentity) livekit.ParticipantID {
	input := fmt.Appendf(nil, "%d:%s%d:%s%d:%s", len(apiKey), apiKey, len(room), room, len(identity), identity)
	digest := sha256.Sum256(input)
	return livekit.ParticipantID("TQ_" + base62.EncodeToString(digest[:]))
}

func (h *TURNAuthHandler) CreateUsername(apiKey string, pID livekit.ParticipantID, ttlSeconds int) (string, int64) {
	// clamp defensively: non-positive TTLs fall back to the default and overflowing ones are capped
	ttlSeconds, _ = config.ClampTURNTTLSeconds(ttlSeconds)
	expiry := time.Now().Add(time.Duration(ttlSeconds) * time.Second).Unix()
	return base62.EncodeToString(fmt.Appendf(nil, "%s|%s|%d", apiKey, pID, expiry)), expiry
}

func (h *TURNAuthHandler) ParseUsername(username string) (string, livekit.ParticipantID, int64, error) {
	decoded, err := base62.DecodeString(username)
	if err != nil {
		return "", "", 0, err
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 3 {
		return "", "", 0, errors.New("invalid username")
	}
	expiry, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", "", 0, err
	}
	if expiry == 0 {
		return "", "", 0, ErrExpired
	}

	return parts[0], livekit.ParticipantID(parts[1]), expiry, nil
}

func (h *TURNAuthHandler) CreatePassword(apiKey string, pID livekit.ParticipantID, expiry int64) (string, error) {
	if expiry == 0 || time.Now().After(time.Unix(expiry, 0)) {
		return "", ErrExpired
	}
	return h.computePassword(apiKey, pID, expiry)
}

func (h *TURNAuthHandler) computePassword(apiKey string, pID livekit.ParticipantID, expiry int64) (string, error) {
	secret := h.keyProvider.GetSecret(apiKey)
	if secret == "" {
		return "", ErrInvalidAPIKey
	}

	keyInput := fmt.Sprintf("%s|%s|%d", secret, pID, expiry)

	sum := sha256.Sum256([]byte(keyInput))
	return base62.EncodeToString(sum[:]), nil
}

func (h *TURNAuthHandler) HandleAuth(ra *turn.RequestAttributes) (userID string, key []byte, ok bool) {
	username := ra.Username
	decoded, err := base62.DecodeString(username)
	if err != nil {
		return "", nil, false
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 3 {
		return "", nil, false
	}
	expiry, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", nil, false
	}
	if expiry == 0 {
		return "", nil, false
	}
	expiryTime := time.Unix(expiry, 0)
	if time.Now().After(expiryTime) {
		// TTL only applies to initial allocation. Refresh / CreatePermission /
		// ChannelBind / Send / Data requests are still authenticated against the
		// username/password but skip the TTL check so long-running sessions can
		// keep refreshing past the credential expiry.
		if ra.Method == stun.MethodAllocate {
			logger.Infow("TURN credential expired", "username", decoded, "participantID", parts[1], "expiry", expiryTime, "method", ra.Method)
			return "", nil, false
		}
	}
	password, err := h.computePassword(parts[0], livekit.ParticipantID(parts[1]), expiry)
	if err != nil {
		logger.Warnw("could not create TURN password", err, "username", decoded)
		return "", nil, false
	}
	return parts[1], turn.GenerateAuthKey(username, LivekitRealm, password), true
}

// BEGIN OPENVIDU BLOCK
// idleTimeoutListener wraps a net.Listener so every accepted connection is closed
// after `timeout` with no traffic in either direction. The embedded TURN server
// reads each accepted TCP connection in a loop with no deadline, so a client that
// reaches the server (even with only an unauthenticated STUN Binding) and then
// stays silent would otherwise hold the connection, and any allocation, open until
// it closes on its own. An active relay carries media, allocation refreshes and
// ICE consent checks well within the window, so only a truly idle connection is
// dropped. The timeout comes from turn.tcp_connection_idle_timeout_seconds.
type idleTimeoutListener struct {
	net.Listener
	timeout time.Duration
}

func (l idleTimeoutListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &idleTimeoutConn{Conn: conn, timeout: l.timeout}, nil
}

// idleTimeoutConn resets the read deadline on every read and write, so the
// connection is dropped only after `timeout` with no activity in either direction.
type idleTimeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c *idleTimeoutConn) arm() {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
}

func (c *idleTimeoutConn) Read(b []byte) (int, error) {
	c.arm()
	return c.Conn.Read(b)
}

func (c *idleTimeoutConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.arm()
	return n, err
}

// END OPENVIDU BLOCK

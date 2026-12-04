// BEGIN OPENVIDU BLOCK
package rtc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/livekit/mediatransportutil/pkg/rtcconfig"
	"github.com/livekit/protocol/livekit"
)

func TestIsPublicIP(t *testing.T) {
	for ip, public := range map[string]bool{
		"10.30.0.23":      false,
		"172.17.0.1":      false,
		"192.168.1.10":    false,
		"100.64.3.2":      false,
		"127.0.0.1":       false,
		"169.254.169.254": false,
		"fd00::1":         false,
		"fe80::1":         false,
		"34.244.97.66":    true,
		"203.0.113.7":     true,
		"100.128.0.1":     true,
		"2a05:d018::1":    true,
	} {
		require.Equal(t, public, isPublicIP(net.ParseIP(ip)), ip)
	}
	require.False(t, isPublicIP(nil))
}

func TestIsInternalAddress(t *testing.T) {
	for address, internal := range map[string]bool{
		"10.30.0.86":               true,
		"127.0.0.1":                true,
		"::1":                      true,
		"100.64.3.2":               true,
		"fd00::1":                  true,
		"169.254.10.1":             true,
		" 10.42.1.7 ":              true,
		"10.42.1.7, 10.30.0.86":    true,
		"54.217.18.206":            false,
		"54.217.18.206, 10.30.0.5": false,
		"10.30.0.5, 54.217.18.206": false,
		"2a05:d018::1":             false,
		"0.0.0.0":                  false,
		"":                         false,
		"  ":                       false,
		"unknown":                  false,
		"10.30.0.86:39083":         false,
	} {
		require.Equal(t, internal, IsInternalAddress(address), "%q", address)
	}
}

func TestRequestHost(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7780/rtc", nil)
	require.Equal(t, "127.0.0.1:7780", RequestHost(request))

	request.Header.Set("X-Forwarded-Host", "openvidu.example.com")
	require.Equal(t, "openvidu.example.com", RequestHost(request))

	request.Header.Set("X-Forwarded-Host", " openvidu.example.com:443 , proxy.internal")
	require.Equal(t, "openvidu.example.com:443", RequestHost(request))

	request = httptest.NewRequest(http.MethodGet, "/rtc", nil)
	request.Host = ""
	require.Equal(t, "", RequestHost(request))

	// a value too long to be a host is left out
	longest := strings.Repeat("a", 249) + ".dev:65535"
	request.Host = longest
	require.Equal(t, longest, RequestHost(request))
	request.Host = "a" + longest
	require.Equal(t, "", RequestHost(request))
	request.Host = "127.0.0.1:7880"
	request.Header.Set("X-Forwarded-Host", strings.Repeat("a", 1<<16)+".example.com")
	require.Equal(t, "", RequestHost(request))
}

func TestSignalHost(t *testing.T) {
	require.Equal(t, "", SignalHost(nil))
	SetSignalHost(nil, "openvidu.example.com")

	client := &livekit.ClientInfo{Sdk: livekit.ClientInfo_GO, Address: "127.0.0.1"}
	require.Equal(t, "", SignalHost(client))

	SetSignalHost(client, "master-node:7780")
	require.Equal(t, "master-node:7780", SignalHost(client))

	// a new host replaces the previous one
	SetSignalHost(client, "openvidu.example.com")
	require.Equal(t, "openvidu.example.com", SignalHost(client))
	require.Equal(t, "127.0.0.1", client.Address)

	// the host reaches the node that hosts the room inside the session start message
	serialized, err := proto.Marshal(&livekit.StartSession{Identity: "EG_test", Client: client})
	require.NoError(t, err)
	session := &livekit.StartSession{}
	require.NoError(t, proto.Unmarshal(serialized, session))
	require.Equal(t, "openvidu.example.com", SignalHost(session.Client))
	require.Equal(t, livekit.ClientInfo_GO, session.Client.Sdk)
	require.Equal(t, "openvidu.example.com", SignalHost(proto.Clone(session.Client).(*livekit.ClientInfo)))

	// the other unknown fields of the message are kept, and a host a client wrote is not
	other := protowire.AppendVarint(protowire.AppendTag(nil, 9000, protowire.VarintType), 7)
	forged := protowire.AppendString(protowire.AppendTag(nil, signalHostField, protowire.BytesType), "forged.example.com")
	client.ProtoReflect().SetUnknown(append(append([]byte{}, other...), forged...))
	require.Equal(t, "forged.example.com", SignalHost(client))
	SetSignalHost(client, "")
	require.Equal(t, "", SignalHost(client))
	require.Equal(t, other, []byte(client.ProtoReflect().GetUnknown()))
}

func TestIsPublicHost(t *testing.T) {
	resolved := map[string][]string{
		"openvidu.example.com": {"34.244.97.66"},
		"dual.example.com":     {"34.244.97.66", "2a05:d018::1"},
		"vpc.example.com":      {"10.30.0.23"},
		"mixed.example.com":    {"34.244.97.66", "10.30.0.23"},
		"ov-livekit-server-internal.openvidu.svc.cluster.local": {"10.43.12.8"},
	}
	lookups := 0
	defaultLookup := lookupHostIPs
	lookupHostIPs = func(_ context.Context, name string) ([]net.IPAddr, error) {
		lookups++
		ips, found := resolved[name]
		if !found {
			return nil, errors.New("no such host")
		}
		addresses := make([]net.IPAddr, 0, len(ips))
		for _, ip := range ips {
			addresses = append(addresses, net.IPAddr{IP: net.ParseIP(ip)})
		}
		return addresses, nil
	}
	t.Cleanup(func() {
		lookupHostIPs = defaultLookup
		clear(hostLookups)
	})
	clear(hostLookups)

	// addresses and names without a dot need no lookup
	for host, public := range map[string]bool{
		"":                    false,
		"127.0.0.1:7780":      false,
		"10.30.0.23":          false,
		"[fd00::1]:7780":      false,
		"[::1]:7780":          false,
		"localhost:7780":      false,
		"master-node:7780":    false,
		"ov-livekit-server":   false,
		"34.244.97.66":        true,
		"34.244.97.66:443":    true,
		"[2a05:d018::1]:443":  true,
		"2a05:d018::1":        true,
		"not a host name:443": false,
		strings.Repeat("a", 1<<16) + ".example.com": false,
	} {
		require.Equal(t, public, IsPublicHost(host), "%q", host)
	}
	require.Zero(t, lookups)

	for host, public := range map[string]bool{
		"openvidu.example.com":     true,
		"OpenVidu.Example.com:443": true,
		"openvidu.example.com.":    true,
		"dual.example.com":         true,
		"vpc.example.com:443":      false,
		"mixed.example.com":        false,
		"unknown.example.com":      false,
		"ov-livekit-server-internal.openvidu.svc.cluster.local:7780": false,
	} {
		require.Equal(t, public, IsPublicHost(host), "%q", host)
	}

	// every name is resolved once, the next answers come from the cache
	require.Equal(t, 6, lookups)
	require.True(t, IsPublicHost("openvidu.example.com:443"))
	require.False(t, IsPublicHost("unknown.example.com"))
	require.Equal(t, 6, lookups)
}

func TestPrivateHostIPs(t *testing.T) {
	localPrivateIP := func(t *testing.T) string {
		localIPs, err := rtcconfig.GetLocalIPAddresses(false, false, nil, nil)
		if err != nil {
			t.Skipf("could not get local IP addresses: %v", err)
		}
		for _, ip := range localIPs {
			if isPrivateIP(net.ParseIP(ip)) {
				return ip
			}
		}
		t.Skip("no private IP in this host")
		return ""
	}

	t.Run("the private IP of the node in the cluster", func(t *testing.T) {
		ip := localPrivateIP(t)
		// it wins over the mappings: the local side of one may not be reachable from other nodes
		require.Equal(t, []string{ip}, PrivateHostIPs([]string{"34.244.97.66/10.30.0.23"}, ip))
	})

	t.Run("nodes that reach each other through public IPs", func(t *testing.T) {
		require.Empty(t, PrivateHostIPs([]string{"34.244.97.66/10.30.0.23"}, "34.244.97.66"))
	})

	t.Run("a node private IP that is not of this host", func(t *testing.T) {
		// 10.255.255.254 is private, but no interface of this host has it
		require.Empty(t, PrivateHostIPs([]string{"34.244.97.66/10.30.0.23"}, "10.255.255.254"))
	})

	for name, nodePrivateIP := range map[string]string{"unset": "", "loopback": "127.0.0.1", "not an IP": "master-node"} {
		t.Run("single node, node private IP "+name, func(t *testing.T) {
			// local side of the external mappings
			require.Equal(t, []string{"10.30.0.23"},
				PrivateHostIPs([]string{"34.244.97.66/10.30.0.23", "172.17.0.1/172.17.0.1"}, nodePrivateIP))
			// a public IP assigned to the interface itself is not a private network
			require.Empty(t, PrivateHostIPs([]string{"203.0.113.7/203.0.113.7"}, nodePrivateIP))
			// node_ip set by hand, or a node that is not publicly reachable: no mapping
			require.Empty(t, PrivateHostIPs(nil, nodePrivateIP))
		})
	}
}

func TestIsPublicCandidate(t *testing.T) {
	for candidate, public := range map[string]bool{
		"candidate:1 1 udp 2130706431 10.30.0.86 39083 typ host":                                  false,
		"candidate:1 1 udp 2130706431 54.217.18.206 39083 typ host":                               true,
		"candidate:2 1 udp 1694498815 54.217.18.206 37686 typ srflx raddr 10.30.0.86 rport 39083": true,
		"3 1 udp 16777215 34.244.97.66 51234 typ relay raddr 54.217.18.206 rport 37686":           true,
		"candidate:4 1 udp 2130706431 0d2bb1a5-0f2e-4a5c-9c7b-2f6a0a4a3f11.local 51000 typ host":  false,
		"candidate:5 1 tcp 1671430143 10.30.0.86 9 typ host tcptype active":                       false,
		"": false,
	} {
		require.Equal(t, public, isPublicCandidate(webrtc.ICECandidateInit{Candidate: candidate}), candidate)
	}
}

// Gathers the candidates of a peer connection created from the restricted configuration: all of
// them have to be host candidates on the private IPs, also when the base configuration announced
// a public IP instead.
func TestUsePrivateCandidatesOnly(t *testing.T) {
	var privateIP string
	localIPs, err := rtcconfig.GetLocalIPAddresses(false, false, nil, nil)
	require.NoError(t, err)
	for _, ip := range localIPs {
		if isPrivateIP(net.ParseIP(ip)) {
			privateIP = ip
			break
		}
	}
	if privateIP == "" {
		t.Skip("no private IP in this host")
	}

	base := WebRTCConfig{}
	base.SettingEngine.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	base.SettingEngine.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	require.NoError(t, rtcconfig.SetNAT1To1AddressRewriteRules(&base.SettingEngine, []string{"203.0.113.7/" + privateIP}, false))
	base.NAT1To1IPs = []string{"203.0.113.7/" + privateIP}

	gather := func(conf WebRTCConfig) []string {
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(conf.SettingEngine)).NewPeerConnection(webrtc.Configuration{})
		require.NoError(t, err)
		defer pc.Close()

		_, err = pc.CreateDataChannel("data", nil)
		require.NoError(t, err)
		offer, err := pc.CreateOffer(nil)
		require.NoError(t, err)
		gathered := webrtc.GatheringCompletePromise(pc)
		require.NoError(t, pc.SetLocalDescription(offer))
		<-gathered

		var addresses []string
		for _, line := range strings.Split(pc.LocalDescription().SDP, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "a=candidate:") {
				continue
			}
			c, err := ice.UnmarshalCandidate(strings.TrimPrefix(line, "a=candidate:"))
			require.NoError(t, err)
			require.Equal(t, ice.CandidateTypeHost, c.Type())
			addresses = append(addresses, c.Address())
		}
		return addresses
	}

	// the base configuration announces the public IP
	require.Contains(t, gather(base), "203.0.113.7")

	restricted := base
	require.NoError(t, restricted.UsePrivateCandidatesOnly([]string{privateIP}))
	require.True(t, restricted.PrivateCandidatesOnly)
	require.Equal(t, []string{privateIP + "/" + privateIP}, restricted.NAT1To1IPs)
	addresses := gather(restricted)
	require.NotEmpty(t, addresses)
	for _, address := range addresses {
		require.Equal(t, privateIP, address)
	}
	require.True(t, restricted.announcesAddress(privateIP))
	for _, address := range []string{"203.0.113.7", "198.51.100.4", "::1", "", "not an address"} {
		require.False(t, restricted.announcesAddress(address), "%q", address)
	}

	// the configuration it was copied from is left as it was
	require.False(t, base.PrivateCandidatesOnly)
	require.Contains(t, gather(base), "203.0.113.7")
	require.True(t, base.announcesAddress("203.0.113.7"))

	// addresses that are not IPs are left out
	require.NoError(t, restricted.UsePrivateCandidatesOnly([]string{"", "private", privateIP}))
	require.Equal(t, []string{privateIP + "/" + privateIP}, restricted.NAT1To1IPs)
}

// The candidates of a UDP mux come from the addresses it listens on, which the IP filter of the
// peer connection does not reach: announcesAddress is what leaves the other ones out.
func TestAnnouncesAddressWithUDPMux(t *testing.T) {
	localIPs, err := rtcconfig.GetLocalIPAddresses(false, false, nil, nil)
	require.NoError(t, err)
	var privateIP string
	for _, ip := range localIPs {
		if isPrivateIP(net.ParseIP(ip)) {
			privateIP = ip
			break
		}
	}
	if privateIP == "" || len(localIPs) < 2 {
		t.Skip("this host needs a private IP and one more address")
	}

	mux, err := ice.NewMultiUDPMuxFromPort(0, ice.UDPMuxFromPortWithNetworks(ice.NetworkTypeUDP4))
	require.NoError(t, err)
	defer mux.Close()

	conf := WebRTCConfig{}
	conf.SettingEngine.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	conf.SettingEngine.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	conf.SettingEngine.SetICEUDPMux(mux)
	require.NoError(t, conf.UsePrivateCandidatesOnly([]string{privateIP}))

	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(conf.SettingEngine)).NewPeerConnection(webrtc.Configuration{})
	require.NoError(t, err)
	defer pc.Close()
	_, err = pc.CreateDataChannel("data", nil)
	require.NoError(t, err)
	offer, err := pc.CreateOffer(nil)
	require.NoError(t, err)
	gathered := webrtc.GatheringCompletePromise(pc)
	require.NoError(t, pc.SetLocalDescription(offer))
	<-gathered

	var announced, others []string
	for _, line := range strings.Split(pc.LocalDescription().SDP, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "a=candidate:") {
			continue
		}
		c, err := ice.UnmarshalCandidate(strings.TrimPrefix(line, "a=candidate:"))
		require.NoError(t, err)
		if conf.announcesAddress(c.Address()) {
			announced = append(announced, c.Address())
		} else {
			others = append(others, c.Address())
		}
	}
	require.NotEmpty(t, announced)
	for _, address := range announced {
		require.Equal(t, privateIP, address)
	}
	// the mux gathered the other addresses of the host in spite of the IP filter
	require.NotEmpty(t, others)
}

// END OPENVIDU BLOCK

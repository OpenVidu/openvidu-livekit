// BEGIN OPENVIDU BLOCK
package rtc

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/livekit/mediatransportutil/pkg/rtcconfig"
	"github.com/livekit/protocol/livekit"
)

// 100.64.0.0/10, shared address space (RFC 6598): not routable in the Internet
var sharedAddressSpace = net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func isPrivateIP(ip net.IP) bool {
	return ip != nil && (ip.IsPrivate() || sharedAddressSpace.Contains(ip))
}

// isPublicIP reports whether ip is routable in the Internet. Loopback and link-local
// addresses are neither public nor private.
func isPublicIP(ip net.IP) bool {
	return ip != nil && ip.IsGlobalUnicast() && !isPrivateIP(ip)
}

// IsInternalAddress reports whether a participant reached the signalling endpoint without going
// through the Internet. address is the client address of its connection: an IP, or the list of
// them a chain of proxies writes in X-Forwarded-For. It is internal when every address of the list
// is a private, loopback or link-local one. An empty address, or one that is not an IP, is not.
func IsInternalAddress(address string) bool {
	if strings.TrimSpace(address) == "" {
		return false
	}
	for _, hop := range strings.Split(address, ",") {
		ip := net.ParseIP(strings.TrimSpace(hop))
		if ip == nil || ip.IsUnspecified() || isPublicIP(ip) {
			return false
		}
	}
	return true
}

// maxHostLength is the length of the longest host of a URL: a name of 253 characters, a colon and
// a port of five digits.
const maxHostLength = 259

// RequestHost returns the host the client of a signalling request connected to, as written in its
// URL: the one a proxy received and forwards in X-Forwarded-Host, or the Host of the request. A
// value too long to be a host is left out.
func RequestHost(r *http.Request) string {
	host := r.Host
	if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
		// a chain of proxies writes a list, and its first element is what the client asked for
		first, _, _ := strings.Cut(forwarded, ",")
		host = strings.TrimSpace(first)
	}
	if len(host) > maxHostLength {
		return ""
	}
	return host
}

// signalHostField is the number of the field that carries the signalling host of a participant in
// a livekit.ClientInfo. The message does not define it: the host travels as an unknown field,
// which protobuf keeps when it copies and serialises a message, from the node that takes the
// WebSocket to the node that hosts the room.
const signalHostField = protowire.Number(7880)

// SetSignalHost records in client the host the participant connected to. It replaces the one
// client already has, and an empty host removes it.
func SetSignalHost(client *livekit.ClientInfo, host string) {
	if client == nil {
		return
	}
	message := client.ProtoReflect()
	var fields []byte
	for unknown := message.GetUnknown(); len(unknown) > 0; {
		number, _, length := protowire.ConsumeField(unknown)
		if length < 0 {
			break
		}
		if number != signalHostField {
			fields = append(fields, unknown[:length]...)
		}
		unknown = unknown[length:]
	}
	if host != "" {
		fields = protowire.AppendTag(fields, signalHostField, protowire.BytesType)
		fields = protowire.AppendString(fields, host)
	}
	message.SetUnknown(fields)
}

// SignalHost returns the host recorded with SetSignalHost, or an empty string when there is none.
func SignalHost(client *livekit.ClientInfo) string {
	if client == nil {
		return ""
	}
	host := ""
	for unknown := client.ProtoReflect().GetUnknown(); len(unknown) > 0; {
		number, wireType, tagLength := protowire.ConsumeTag(unknown)
		if tagLength < 0 {
			break
		}
		valueLength := protowire.ConsumeFieldValue(number, wireType, unknown[tagLength:])
		if valueLength < 0 {
			break
		}
		if number == signalHostField && wireType == protowire.BytesType {
			host, _ = protowire.ConsumeString(unknown[tagLength:])
		}
		unknown = unknown[tagLength+valueLength:]
	}
	return host
}

const (
	hostLookupTimeout = 2 * time.Second
	hostLookupTTL     = time.Minute
	maxHostLookups    = 256
)

type hostLookup struct {
	public  bool
	expires time.Time
}

var (
	hostLookupsLock sync.Mutex
	hostLookups     = make(map[string]hostLookup)
	lookupHostIPs   = func(ctx context.Context, name string) ([]net.IPAddr, error) {
		return net.DefaultResolver.LookupIPAddr(ctx, name)
	}
)

// IsPublicHost reports whether host, with or without a port, is an address of the Internet: a
// public IP, or a name that resolves to public IPs only. An empty host, one too long to be a
// host, a name without a dot and a name that does not resolve are not. The result for a name is
// kept for a minute.
func IsPublicHost(host string) bool {
	if len(host) > maxHostLength {
		return false
	}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if ip := net.ParseIP(host); ip != nil {
		return isPublicIP(ip)
	}
	if !strings.Contains(host, ".") {
		return false
	}

	hostLookupsLock.Lock()
	lookup, found := hostLookups[host]
	hostLookupsLock.Unlock()
	if found && time.Now().Before(lookup.expires) {
		return lookup.public
	}

	ctx, cancel := context.WithTimeout(context.Background(), hostLookupTimeout)
	defer cancel()
	addresses, err := lookupHostIPs(ctx, host)
	public := err == nil && len(addresses) > 0
	for _, address := range addresses {
		public = public && isPublicIP(address.IP)
	}

	hostLookupsLock.Lock()
	if len(hostLookups) >= maxHostLookups {
		clear(hostLookups)
	}
	hostLookups[host] = hostLookup{public: public, expires: time.Now().Add(hostLookupTTL)}
	hostLookupsLock.Unlock()
	return public
}

// PrivateHostIPs returns the IPs of this node that Egress reaches without leaving the private
// network of the deployment, or none when there is no such network to restrict Egress to.
//
// nodePrivateIP is the address the other nodes of the cluster reach this one at
// (openvidu.node.private_ip). It is returned when it is a private address of this host. A public
// address means the nodes talk to each other through public addresses, and an address that does
// not belong to this host that the server runs in a network of its own: none is returned.
//
// A single node deployment leaves nodePrivateIP unset or as a loopback address. Egress then runs
// in this same host and reaches any of its addresses. nat1To1IPs holds the "external/local"
// mappings found for use_external_ip: the local side of each one is returned, which behind a 1:1
// NAT is the private address of the node.
func PrivateHostIPs(nat1To1IPs []string, nodePrivateIP string) []string {
	if ip := net.ParseIP(nodePrivateIP); ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
		if isPrivateIP(ip) && isLocalIP(ip) {
			return []string{ip.String()}
		}
		return nil
	}

	var ips []string
	for _, mapping := range nat1To1IPs {
		if parts := strings.Split(mapping, "/"); len(parts) == 2 && parts[0] != parts[1] && isPrivateIP(net.ParseIP(parts[1])) {
			ips = append(ips, parts[1])
		}
	}
	return ips
}

func isLocalIP(ip net.IP) bool {
	localIPs, err := rtcconfig.GetLocalIPAddresses(false, true, nil, nil)
	if err != nil {
		return false
	}
	for _, localIP := range localIPs {
		if ip.Equal(net.ParseIP(localIP)) {
			return true
		}
	}
	return false
}

// hostIPs is a set of addresses of this host.
type hostIPs []net.IP

func (ips hostIPs) contain(ip net.IP) bool {
	for _, hostIP := range ips {
		if hostIP.Equal(ip) {
			return true
		}
	}
	return false
}

// UsePrivateCandidatesOnly restricts the peer connections created from c to the private network:
// they gather and announce only privateIPs as host candidates, and ignore the remote candidates
// with a public address.
func (c *WebRTCConfig) UsePrivateCandidatesOnly(privateIPs []string) error {
	ips := make(hostIPs, 0, len(privateIPs))
	mappings := make([]string, 0, len(privateIPs))
	for _, privateIP := range privateIPs {
		if ip := net.ParseIP(privateIP); ip != nil {
			ips = append(ips, ip)
			mappings = append(mappings, privateIP+"/"+privateIP)
		}
	}
	if err := rtcconfig.SetNAT1To1AddressRewriteRules(&c.SettingEngine, mappings, false); err != nil {
		return err
	}
	c.SettingEngine.SetIPFilter(ips.contain)
	c.NAT1To1IPs = mappings
	c.privateIPs = ips
	c.PrivateCandidatesOnly = true
	return nil
}

// announcesAddress reports whether the transports created from c announce a local candidate with
// the given address: any of them, or with PrivateCandidatesOnly only the private ones. The
// gathering of candidates does not apply the IP filter to the addresses of a UDP mux.
func (c *WebRTCConfig) announcesAddress(address string) bool {
	return !c.PrivateCandidatesOnly || c.privateIPs.contain(net.ParseIP(address))
}

// UsesPrivateCandidatesOnly reports whether the transports of the participant are restricted to
// the private network of the node.
func (p *ParticipantImpl) UsesPrivateCandidatesOnly() bool {
	return p.params.Config != nil && p.params.Config.PrivateCandidatesOnly
}

// isPublicICECandidate reports whether the address of candidate is routable in the Internet.
// mDNS names and the end-of-candidates candidate are not.
func isPublicICECandidate(candidate ice.Candidate) bool {
	if candidate == nil {
		return false
	}
	return isPublicIP(net.ParseIP(candidate.Address()))
}

func isPublicCandidate(candidate webrtc.ICECandidateInit) bool {
	candidateValue := strings.TrimPrefix(candidate.Candidate, "candidate:")
	if candidateValue == "" {
		return false
	}
	c, err := ice.UnmarshalCandidate(candidateValue)
	if err != nil {
		return false
	}
	return isPublicICECandidate(c)
}

// END OPENVIDU BLOCK

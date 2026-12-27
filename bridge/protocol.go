// Package bridge implements the mygo-netbridge/v1 ("App Network Assistant")
// NDJSON IPC protocol, desktop AF_UNIX socket security via MyGo-Helper/localipc,
// Android FD stream serving, and client session helpers.
//
// Security boundary: bridge is strictly isolated from daemon administration
// (ctl.sock). It never carries network_secret, raw TOML configurations,
// tailscaled.state, private keys, or NetKey HMAC material—only non-reversible
// PublicNetID values and least-privilege network/peer/proxy operations.
package bridge

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"unicode"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

const (
	// Protocol identifies the App Network Assistant IPC wire protocol.
	Protocol = "mygo-netbridge/v1"
	// ProtocolVersion is the integer wire revision for Protocol.
	ProtocolVersion = 1

	maxMetaEntries = 16
	maxMetaKeyLen  = 64
	maxMetaValLen  = 256
	maxFieldLen    = 128
)

// Dataplane describes how the hub currently forwards sibling-app traffic.
type Dataplane string

const (
	// DataplaneTUN indicates system-wide desktop TUN routing (privileged/fusion).
	DataplaneTUN Dataplane = "tun"
	// DataplaneUserspaceSOCKS5 indicates unprivileged desktop userspace SOCKS5 routing.
	DataplaneUserspaceSOCKS5 Dataplane = "userspace_socks5"
	// DataplaneAndroidVPN indicates Android VpnService tun0 routing.
	DataplaneAndroidVPN Dataplane = "android_vpn"
	// DataplaneAndroidUserspace indicates Android non-VPN userspace hub routing (coexists with Clash/VPNs).
	DataplaneAndroidUserspace Dataplane = "android_userspace"
	// DataplaneStandby indicates the hub is currently sleeping or has no active overlay networks.
	DataplaneStandby Dataplane = "standby"
)

// Op names a single mygo-netbridge/v1 protocol operation.
type Op string

const (
	// OpStatus queries hub identity, active dataplane, networks (without secrets), and connected apps.
	OpStatus Op = "status"
	// OpPeers lists currently reachable peers across connected hub networks.
	OpPeers Op = "peers"
	// OpResolve searches peers by NodeID, Service, Meta key/value, PublicNetID, or Host.
	OpResolve Op = "resolve"
	// OpWatch subscribes to coalesced status and peer updates over a streaming connection.
	OpWatch Op = "watch"
	// OpWatchCapabilities subscribes to routing changes without peer enumeration.
	OpWatchCapabilities Op = "watch.capabilities"
	// OpServiceRegister registers a local sibling application's service port and metadata for the connection's lifetime.
	OpServiceRegister Op = "service.register"
	// OpServiceRegisterScoped limits passive wake demand to one selected network.
	OpServiceRegisterScoped Op = "service.register.scoped"
	// OpServiceUnregister explicitly unregisters a previously registered local service.
	OpServiceUnregister Op = "service.unregister"
	// OpLeaseAcquire acquires a standby keep-awake lease for the connection's lifetime.
	OpLeaseAcquire Op = "lease.acquire"
	// OpLeaseAcquireScoped keeps only the selected network awake.
	OpLeaseAcquireScoped Op = "lease.acquire.scoped"
	// OpLeaseRelease explicitly releases a held standby keep-awake lease.
	OpLeaseRelease Op = "lease.release"
	// OpProxySOCKS5 upgrades the connection into a raw SOCKS5 TCP+UDP stream channel.
	OpProxySOCKS5 Op = "proxy.socks5"
	// OpListenAccept blocks for an inbound virtual stream targeting a registered service and hijacks the connection.
	OpListenAccept Op = "listen.accept"
	// OpForward opens or acknowledges an explicit forwarded stream with ForwardHeader metadata.
	OpForward Op = "forward"
)

// Structured error codes returned in Response.Code.
const (
	CodeForbidden   = "forbidden"
	CodeInvalid     = "invalid"
	CodeNotFound    = "not_found"
	CodeUnsupported = "unsupported"
	CodeDisabled    = "disabled"
	CodeInternal    = "internal"
)

var (
	// ErrUnavailable reports that no App Network Assistant hub endpoint could be reached.
	ErrUnavailable = errors.New("bridge: hub unavailable")
	// ErrInvalidRequest reports a syntactically or semantically invalid bridge request.
	ErrInvalidRequest = errors.New("bridge: invalid request")
	// ErrClosed reports operations attempted on a closed bridge session or listener.
	ErrClosed = errors.New("bridge: closed")
)

// APIError represents a structured error response returned by a bridge server.
type APIError struct {
	Code    string
	Message string
}

// Error formats the APIError with its optional structured code.
func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("bridge (%s): %s", e.Code, e.Message)
	}
	return "bridge: " + e.Message
}

// Status summarizes the hub's current App Network Assistant state without exposing any secrets.
type Status struct {
	Protocol        string          `json:"protocol"`
	NodeID          nodeid.NodeID   `json:"node_id"`
	NodeIDFormatted string          `json:"node_id_formatted,omitempty"`
	HelperEnabled   bool            `json:"helper_enabled"`
	NetworkMode     string          `json:"network_mode"`
	Dataplane       Dataplane       `json:"dataplane"`
	Socks5Addr      string          `json:"socks5_addr,omitempty"`
	DNSAddr         string          `json:"dns_addr,omitempty"`
	CallerRouted    bool            `json:"caller_routed"`
	ConnectedApps   []ConnectedApp  `json:"connected_apps,omitempty"`
	Networks        []NetworkStatus `json:"networks,omitempty"`
	Capabilities    []string        `json:"capabilities,omitempty"`
}

// NetworkStatus describes one active or configured hub overlay network using
// only its non-reversible PublicNetID (never network_secret or NetKey bytes).
type NetworkStatus struct {
	CapabilitiesKnown bool `json:"capabilities_known,omitempty"`
	ScopedSOCKS5      bool `json:"scoped_socks5,omitempty"`
	InboundTCP        bool `json:"inbound_tcp,omitempty"`
	// LoopbackTCPPorts lists registered ports eligible for native IPv4 loopback delivery.
	// The listener owner must confirm its own socket before using this optional v1 field.
	LoopbackTCPPorts string `json:"loopback_tcp_ports,omitempty"`
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	Name             string `json:"name"`
	PublicNetID      string `json:"public_net_id"`
	Connected        bool   `json:"connected"`
	SelfIPv4         string `json:"self_ipv4,omitempty"`
	SelfIPv6         string `json:"self_ipv6,omitempty"`
	MagicDNSDomain   string `json:"magic_dns_domain,omitempty"`
	ScopedDomain     string `json:"scoped_domain,omitempty"`
	PeerCount        int    `json:"peer_count,omitempty"`
}

// ServiceRegistration advertises a local sibling app's listening service so
// peers on shared hub networks can discover it and android_userspace mode can forward to it.
type ServiceRegistration struct {
	AppID   string            `json:"app_id"`
	AppName string            `json:"app_name,omitempty"`
	Service string            `json:"service"`
	Port    uint16            `json:"port"`
	Protos  []string          `json:"protos,omitempty"`
	Meta    map[string]string `json:"meta,omitempty"`
}

// ConnectedApp describes one sibling application currently attached to the hub.
type ConnectedApp struct {
	AppID       string                `json:"app_id"`
	AppName     string                `json:"app_name,omitempty"`
	PID         uint32                `json:"pid,omitempty"`
	UID         uint32                `json:"uid,omitempty"`
	Services    []ServiceRegistration `json:"services,omitempty"`
	ActiveLease bool                  `json:"active_lease,omitempty"`
	LeaseReason string                `json:"lease_reason,omitempty"`
	ConnectedAt int64                 `json:"connected_at,omitempty"`
}

// LeaseRequest requests a standby keep-awake lease while a sibling app needs
// inbound reachability or active session stability.
type LeaseRequest struct {
	AppID   string `json:"app_id"`
	AppName string `json:"app_name,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// PeerRecord describes one remote node discovered across the hub's overlay networks.
type PeerRecord struct {
	Paths            []PeerPath            `json:"paths,omitempty"`
	NodeID           nodeid.NodeID         `json:"node_id"`
	NodeIDFormatted  string                `json:"node_id_formatted,omitempty"`
	ComputerID       string                `json:"computer_id,omitempty"`
	DisplayName      string                `json:"display_name,omitempty"`
	Hostname         string                `json:"hostname,omitempty"`
	Platform         string                `json:"platform,omitempty"`
	SameHostVerified bool                  `json:"same_host_verified"`
	IPv4s            []string              `json:"ipv4s,omitempty"`
	IPv6s            []string              `json:"ipv6s,omitempty"`
	ScopedDomain     string                `json:"scoped_domain,omitempty"`
	NetworkIDs       []string              `json:"network_ids,omitempty"`
	PublicNetIDs     []string              `json:"public_net_ids,omitempty"`
	RTTMs            int                   `json:"rtt_ms,omitempty"`
	Services         []ServiceRegistration `json:"services,omitempty"`
}

// ResolveQuery filters peer records by NodeID, Service, Meta key/value, PublicNetID, or Host.
// When Refresh is true, the hub runs an immediate bounded on-demand identity sweep across
// unverified online peers if the requested target is not yet cached.
type ResolveQuery struct {
	NodeID      nodeid.NodeID `json:"node_id,omitempty"`
	Service     string        `json:"service,omitempty"`
	MetaKey     string        `json:"meta_key,omitempty"`
	MetaValue   string        `json:"meta_value,omitempty"`
	PublicNetID string        `json:"public_net_id,omitempty"`
	Host        string        `json:"host,omitempty"`
	Refresh     bool          `json:"refresh,omitempty"`
}

// ListenRequest subscribes a hijacked connection to accept one inbound virtual
// stream for a registered service in userspace hub mode.
type ListenRequest struct {
	AppID   string `json:"app_id"`
	Service string `json:"service"`
	Port    uint16 `json:"port"`
	Proto   string `json:"proto,omitempty"`
}

// ForwardHeader describes the peer and destination metadata of a forwarded virtual stream.
type ForwardHeader struct {
	Service      string        `json:"service"`
	Proto        string        `json:"proto"`
	LocalPort    uint16        `json:"local_port"`
	RemoteAddr   string        `json:"remote_addr"`
	RemoteNodeID nodeid.NodeID `json:"remote_node_id,omitempty"`
	NetworkID    string        `json:"network_id,omitempty"`
}

const (
	CapabilityListenTCP         = "listen.accept.tcp"
	CapabilityScopedSOCKS5      = "proxy.socks5.scoped"
	CapabilityScopedWake        = "wake.scoped"
	CapabilityWatchCapabilities = "watch.capabilities"
)

// WatchEvent carries a coalesced update. Full replaces the peer set, including
// an explicit empty array. Revision increases within one negotiated stream.
type WatchEvent struct {
	Kind     string       `json:"kind"`
	Status   *Status      `json:"status,omitempty"`
	Peers    []PeerRecord `json:"peers,omitzero"`
	Full     bool         `json:"full,omitempty"`
	Revision uint64       `json:"revision,omitempty"`
}

// normalizeWatchPeers restores empty peer sets omitted by legacy v1 encoders.
func normalizeWatchPeers(ev *WatchEvent) {
	if ev.Peers != nil {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(ev.Kind))
	if ev.Full || kind == "snapshot" || kind == "peers" || (kind == "update" && ev.Revision == 0) {
		ev.Peers = []PeerRecord{}
	}
}

// hasCapability matches a normalized capability token.
func hasCapability(st Status, name string) bool {
	for _, c := range st.Capabilities {
		if strings.EqualFold(strings.TrimSpace(c), name) {
			return true
		}
	}
	return false
}

// Request is one NDJSON line sent from a bridge client to the hub server.
type Request struct {
	WakeNetworkID  string               `json:"wake_network_id,omitempty"`
	WatchSnapshots bool                 `json:"watch_snapshots,omitempty"`
	Protocol       string               `json:"protocol"`
	Version        int                  `json:"version"`
	Op             Op                   `json:"op"`
	Resolve        *ResolveQuery        `json:"resolve,omitempty"`
	Service        *ServiceRegistration `json:"service,omitempty"`
	Lease          *LeaseRequest        `json:"lease,omitempty"`
	Listen         *ListenRequest       `json:"listen,omitempty"`
	Forward        *ForwardHeader       `json:"forward,omitempty"`
}

// Response is one NDJSON line returned from the hub server to a bridge client.
type Response struct {
	Protocol string         `json:"protocol"`
	Version  int            `json:"version"`
	OK       bool           `json:"ok"`
	Code     string         `json:"code,omitempty"`
	Error    string         `json:"error,omitempty"`
	Status   *Status        `json:"status,omitempty"`
	Peers    []PeerRecord   `json:"peers,omitempty"`
	Event    *WatchEvent    `json:"event,omitempty"`
	Forward  *ForwardHeader `json:"forward,omitempty"`
}

// IsKnownOp reports whether op is a supported mygo-netbridge/v1 operation.
func IsKnownOp(op Op) bool {
	switch op {
	case OpStatus, OpPeers, OpResolve, OpWatch, OpWatchCapabilities,
		OpServiceRegister, OpServiceRegisterScoped, OpServiceUnregister,
		OpLeaseAcquire, OpLeaseAcquireScoped, OpLeaseRelease,
		OpProxySOCKS5, OpListenAccept, OpForward:
		return true
	default:
		return false
	}
}

// ValidateServiceRegistration checks and normalizes a ServiceRegistration payload.
// Inputs: reg pointer to validate and normalize in place.
// Returns: ErrInvalidRequest on empty required fields, bad protos, or oversized metadata.
func ValidateServiceRegistration(reg *ServiceRegistration) error {
	if reg == nil {
		return fmt.Errorf("%w: missing service payload", ErrInvalidRequest)
	}
	reg.AppID = strings.TrimSpace(reg.AppID)
	reg.AppName = strings.TrimSpace(reg.AppName)
	reg.Service = strings.TrimSpace(reg.Service)
	if !isSafeToken(reg.AppID, maxFieldLen) {
		return fmt.Errorf("%w: invalid app_id", ErrInvalidRequest)
	}
	if reg.AppName != "" && !isSafeText(reg.AppName, maxFieldLen) {
		return fmt.Errorf("%w: invalid app_name", ErrInvalidRequest)
	}
	if !isSafeToken(reg.Service, maxFieldLen) {
		return fmt.Errorf("%w: invalid service name", ErrInvalidRequest)
	}
	if reg.Port == 0 {
		return fmt.Errorf("%w: service port must be non-zero", ErrInvalidRequest)
	}
	if len(reg.Protos) == 0 {
		reg.Protos = []string{"tcp"}
	} else {
		if len(reg.Protos) > 4 {
			return fmt.Errorf("%w: too many protocols", ErrInvalidRequest)
		}
		seen := map[string]bool{}
		clean := make([]string, 0, len(reg.Protos))
		for _, p := range reg.Protos {
			lp := strings.ToLower(strings.TrimSpace(p))
			if lp != "tcp" && lp != "udp" {
				return fmt.Errorf("%w: unsupported proto %q", ErrInvalidRequest, p)
			}
			if !seen[lp] {
				seen[lp] = true
				clean = append(clean, lp)
			}
		}
		reg.Protos = clean
	}
	if len(reg.Meta) > maxMetaEntries {
		return fmt.Errorf("%w: too many metadata entries", ErrInvalidRequest)
	}
	if len(reg.Meta) > 0 {
		cleanMeta := make(map[string]string, len(reg.Meta))
		for k, v := range reg.Meta {
			ck := strings.TrimSpace(k)
			cv := strings.TrimSpace(v)
			if !isSafeToken(ck, maxMetaKeyLen) || !isSafeText(cv, maxMetaValLen) {
				return fmt.Errorf("%w: invalid metadata entry", ErrInvalidRequest)
			}
			cleanMeta[ck] = cv
		}
		reg.Meta = cleanMeta
	}
	return nil
}

// ValidateLeaseRequest checks and normalizes a LeaseRequest payload.
func ValidateLeaseRequest(req *LeaseRequest) error {
	if req == nil {
		return fmt.Errorf("%w: missing lease payload", ErrInvalidRequest)
	}
	req.AppID = strings.TrimSpace(req.AppID)
	req.AppName = strings.TrimSpace(req.AppName)
	req.Reason = strings.TrimSpace(req.Reason)
	if !isSafeToken(req.AppID, maxFieldLen) {
		return fmt.Errorf("%w: invalid app_id", ErrInvalidRequest)
	}
	if req.AppName != "" && !isSafeText(req.AppName, maxFieldLen) {
		return fmt.Errorf("%w: invalid app_name", ErrInvalidRequest)
	}
	if req.Reason != "" && !isSafeText(req.Reason, maxMetaValLen) {
		return fmt.Errorf("%w: invalid lease reason", ErrInvalidRequest)
	}
	return nil
}

// ValidateListenRequest normalizes a TCP stream request. Registrations can also advertise UDP.
func ValidateListenRequest(req *ListenRequest) error {
	if req == nil {
		return fmt.Errorf("%w: missing listen payload", ErrInvalidRequest)
	}
	req.AppID = strings.TrimSpace(req.AppID)
	req.Service = strings.TrimSpace(req.Service)
	req.Proto = strings.ToLower(strings.TrimSpace(req.Proto))
	if req.Proto == "" {
		req.Proto = "tcp"
	}
	if !isSafeToken(req.AppID, maxFieldLen) || !isSafeToken(req.Service, maxFieldLen) {
		return fmt.Errorf("%w: invalid app_id or service", ErrInvalidRequest)
	}
	if req.Port == 0 {
		return fmt.Errorf("%w: listen port must be non-zero", ErrInvalidRequest)
	}
	if req.Proto != "tcp" {
		return fmt.Errorf("%w: unsupported proto %q", ErrInvalidRequest, req.Proto)
	}
	return nil
}

// ValidateForwardHeader checks and normalizes a ForwardHeader payload.
func ValidateForwardHeader(hdr *ForwardHeader) error {
	if hdr == nil {
		return fmt.Errorf("%w: missing forward header", ErrInvalidRequest)
	}
	hdr.Service = strings.TrimSpace(hdr.Service)
	hdr.Proto = strings.ToLower(strings.TrimSpace(hdr.Proto))
	hdr.RemoteAddr = strings.TrimSpace(hdr.RemoteAddr)
	hdr.NetworkID = strings.TrimSpace(hdr.NetworkID)
	if hdr.Proto == "" {
		hdr.Proto = "tcp"
	}
	if !isSafeToken(hdr.Service, maxFieldLen) {
		return fmt.Errorf("%w: invalid service", ErrInvalidRequest)
	}
	if hdr.Proto != "tcp" && hdr.Proto != "udp" {
		return fmt.Errorf("%w: unsupported proto %q", ErrInvalidRequest, hdr.Proto)
	}
	if hdr.LocalPort == 0 {
		return fmt.Errorf("%w: local_port must be non-zero", ErrInvalidRequest)
	}
	if hdr.RemoteAddr != "" && !isSafeText(hdr.RemoteAddr, maxMetaValLen) {
		return fmt.Errorf("%w: invalid remote_addr", ErrInvalidRequest)
	}
	return nil
}

// isSafeToken reports whether s is non-empty, within maxLen, and free of whitespace or control chars.
func isSafeToken(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// isSafeText reports whether s is within maxLen and free of ASCII/Unicode control characters.
func isSafeText(s string, maxLen int) bool {
	if len(s) > maxLen {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// staticAddr implements net.Addr for virtual bridge listeners and forwarded connections.
type staticAddr struct {
	network string
	address string
}

// Network returns the static address network label.
func (a staticAddr) Network() string { return a.network }

// String returns the static address string.
func (a staticAddr) String() string { return a.address }

var _ net.Addr = staticAddr{}

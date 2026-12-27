package netaddr

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/internal/workcache"
)

var (
	localInterfaces = workcache.New[struct{}, *interfaceView](1, 2)
	ptrAnswers      = workcache.New[question, []string](256, 3)
	hostAnswers     = workcache.New[question, []net.IP](256, 3)
	cliAnswers      = workcache.New[string, cliResult](2, 1)
	systemAnswers   = newSystemAnswers()
	lookupOSIP      = defaultSystemLookupIP
)

// newSystemAnswers limits simultaneous OS lookups even when callers stop waiting.
func newSystemAnswers() *workcache.Cache[string, []net.IP] {
	return workcache.New[string, []net.IP](128, 3)
}

// interfaceView scopes optional name evidence to the exact snapshot it was verified against.
type interfaceView struct {
	ifaces []InterfaceSnapshot
	mesh   atomic.Pointer[MeshProbeResult]
}

// question scopes direct lookups to one numeric resolver and canonical query.
type question struct{ server, name string }

// cliResult is a cached, immutable result from an explicit desktop diagnostic.
type cliResult struct {
	domain string
	ips    []string
}

// InvalidateLocalCache invalidates interface and resolver views after a local link or DNS change.
// Peer updates and listener port changes do not require this operation.
func InvalidateLocalCache() {
	localInterfaces.Clear()
	ptrAnswers.Clear()
	hostAnswers.Clear()
	cliAnswers.Clear()
	systemAnswers.Clear()
}

// LookupSystemIP coalesces explicit system name resolution across dialers. Waiters
// can time out without freeing the operating-system slot before the call returns.
func LookupSystemIP(ctx context.Context, host string) ([]net.IP, error) {
	key := strings.ToLower(strings.TrimSpace(host))
	if key == "" {
		return nil, errors.New("netaddr: empty host")
	}
	result, err := systemAnswers.Get(ctx, key, 8*time.Second, 5*time.Second, 2*time.Second, func(context.Context) ([]net.IP, error) {
		return lookupOSIP(context.Background(), key)
	})
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, len(result))
	for i, ip := range result {
		out[i] = slices.Clone(ip)
	}
	return out, nil
}

// currentView takes a single snapshot for concurrent readers, including empty results.
func currentView(ctx context.Context) (*interfaceView, error) {
	return localInterfaces.Get(ctx, struct{}{}, 2*time.Second, localEndpointCacheTTL, 2*time.Second, func(context.Context) (*interfaceView, error) {
		ifaces, err := currentInterfaceSnapshots()
		if err != nil {
			return nil, err
		}
		return &interfaceView{ifaces: ifaces}, nil
	})
}

// cachedInterfaces returns a read-only snapshot shared across all listener ports.
func cachedInterfaces(ctx context.Context) ([]InterfaceSnapshot, error) {
	v, err := currentView(ctx)
	if err != nil {
		return nil, err
	}
	return v.ifaces, nil
}

// DetectLocalEndpoints projects current interfaces and supplied bridge data without IPC, DNS or subprocesses.
// A nil status leaves the assistant out of the result. Call InvalidateLocalCache on local network changes.
func DetectLocalEndpoints(ctx context.Context, port string, hub *bridge.Status) []AdvertisedEndpoint {
	eps, _ := ReadLocalEndpoints(ctx, port, hub)
	return eps
}

// ReadLocalEndpoints reports interface enumeration failures separately from a valid empty set.
// A partial result contains only supplied bridge data. Do not persist it as a full withdrawal.
func ReadLocalEndpoints(ctx context.Context, port string, hub *bridge.Status) ([]AdvertisedEndpoint, error) {
	v, err := currentView(ctx)
	if err != nil {
		return MergeBridgeStatus(nil, port, hub), err
	}
	var evidence MeshProbeResult
	if m := v.mesh.Load(); m != nil {
		evidence = *m
	}
	return MergeBridgeStatus(ClassifyInterfaces(v.ifaces, port, evidence), port, hub), nil
}

// MergeBridgeStatus projects only supplied addresses and concrete host names, without resolution.
func MergeBridgeStatus(eps []AdvertisedEndpoint, port string, st *bridge.Status) []AdvertisedEndpoint {
	return mergeBridgeStatusWithContext(context.Background(), eps, port, st, nil, false)
}

// RecoverBridgeNames explicitly verifies names for older bridges that report bare zones.
func RecoverBridgeNames(ctx context.Context, eps []AdvertisedEndpoint, port string, st *bridge.Status) []AdvertisedEndpoint {
	return mergeBridgeStatusWithContext(ctx, eps, port, st, nil, true)
}

// ProbeLocalEndpoints is an explicit diagnostic. It may contact the assistant, dedicated
// resolvers, the system mDNS resolver and desktop CLI tools. Never use it to render a list.
func ProbeLocalEndpoints(ctx context.Context, port string, hub *bridge.Status) []AdvertisedEndpoint {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if hub == nil {
		probeMu.RLock()
		probe := bridgeStatusProbeFn
		probeMu.RUnlock()
		if probe != nil {
			hub, _ = probe(ctx)
		}
	}
	view, err := currentView(ctx)
	if err != nil {
		return MergeBridgeStatus(nil, port, hub)
	}
	ifaces := view.ifaces
	mesh := probeLocalMeshDomainsWithHub(ctx, ifaces, hub)
	if ctx.Err() == nil {
		view.mesh.Store(&mesh)
	}
	var fallback []string
	if (hub == nil || hub.DNSAddr == "") && hasFusionTUNInterface(ifaces) {
		probeMu.RLock()
		fallback = slices.Clone(fusionDNSServers)
		probeMu.RUnlock()
	}
	return mergeBridgeStatusWithContext(ctx, ClassifyInterfaces(ifaces, port, mesh), port, hub, fallback, true)
}

// LookupPTRAt resolves a numeric address through a specific resolver and coalesces repeated requests.
func LookupPTRAt(ctx context.Context, server, ip string) ([]string, error) {
	addr := net.ParseIP(ip)
	server = normalizeDNSServerAddr(server)
	if addr == nil || server == "" {
		return nil, errors.New("netaddr: invalid PTR lookup arguments")
	}
	key := question{server, addr.String()}
	result, err := ptrAnswers.Get(ctx, key, directDNSQueryTimeout, 30*time.Second, 5*time.Second, func(job context.Context) ([]string, error) { return lookupPTRAt(job, key.server, key.name) })
	return slices.Clone(result), err
}

// LookupHostAt queries only the selected resolver. Link-local names never go to unicast DNS.
func LookupHostAt(ctx context.Context, server, host string) ([]net.IP, error) {
	key := question{normalizeDNSServerAddr(server), strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))}
	if key.server == "" || key.name == "" || key.name == "local" || strings.HasSuffix(key.name, ".local") {
		return nil, errors.New("netaddr: invalid direct lookup arguments")
	}
	result, err := hostAnswers.Get(ctx, key, directDNSQueryTimeout, 15*time.Second, 5*time.Second, func(job context.Context) ([]net.IP, error) { return lookupHostAt(job, key.server, key.name+".") })
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, len(result))
	for i, ip := range result {
		out[i] = slices.Clone(ip)
	}
	return out, nil
}

// cachedCLI bounds diagnostics even if the requested utility is absent or unhealthy.
func cachedCLI(ctx context.Context, kind string, probe func(context.Context) (string, []string)) (string, []string) {
	result, _ := cliAnswers.Get(ctx, kind, 1200*time.Millisecond, localEndpointCacheTTL, 30*time.Second, func(job context.Context) (cliResult, error) {
		domain, ips := probe(job)
		if domain == "" && len(ips) == 0 {
			return cliResult{}, errors.New("no local mesh information")
		}
		return cliResult{domain, ips}, nil
	})
	return result.domain, slices.Clone(result.ips)
}

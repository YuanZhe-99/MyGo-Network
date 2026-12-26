package peerdisc

import (
	"context"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// probeTask describes one concrete bounded on-demand ProbeEndpoint target.
type probeTask struct {
	channel     Channel
	networkID   string
	networkName string
	publicNetID string
	host        string
	port        uint16
	addr        string
	cacheKey    probeKey
	displayName string
	platform    string
	rttMs       int
	dial        func(context.Context, string, string) (net.Conn, error)
}

// probeHit records a positive ProbeEndpoint outcome alongside its originating task.
type probeHit struct {
	task     probeTask
	identity ProbedIdentity
}

// Refresh explicitly requests a bounded sweep of current peers and LAN discovery.
// A nil context, PassiveOnly, suspension and a denied permit suppress active work.
func (e *Engine) Refresh(parent context.Context, in Input) Snapshot {
	ctx, cancel, gen, seq := e.begin(parent, true)
	defer cancel()
	if parent != nil && !in.PassiveOnly && e.active(ctx, gen) {
		var wg sync.WaitGroup
		if e.lan != nil && in.LANPeers == nil {
			wg.Go(func() {
				e.queryLAN(ctx, gen, nodeid.NodeID{})
			})
		}
		if e.cfg.ProbeEndpoint != nil {
			tasks := e.collectTasks(in, nodeid.NodeID{}, e.cfg.BridgeClient)
			e.runProbeTasks(ctx, gen, tasks, nodeid.NodeID{})
		}
		wg.Wait()
	}
	return e.publish(ctx, gen, seq, in)
}

// collectTasks limits candidate expansion and never scans unrelated known identities.
func (e *Engine) collectTasks(in Input, target nodeid.NodeID, client *bridge.Client) []probeTask {
	const maxTasks = 512
	self := e.selfNodeID()
	networks := indexHubNetworks(in.HubStatus)
	selfIPs := collectSelfIPs(in.HubStatus)
	seen := make(map[probeKey]bool)
	var tasks []probeTask
	add := func(base probeTask, id nodeid.NodeID, ips []string, ports []uint16) {
		if !id.IsZero() && id == self {
			return
		}
		if !target.IsZero() {
			if id.IsZero() && !in.AllowProbeSweep || !id.IsZero() && id != target {
				return
			}
			id = target
		}
		ports = e.candidatePortsForNode(id, ports)
		if len(ports) == 0 || len(ips) == 0 {
			return
		}
		if base.channel == ChannelStandalone {
			base.dial = e.dialerForStandalone(base.networkID)
		}
		for _, ip := range ips {
			for _, port := range ports {
				if len(tasks) >= maxTasks {
					return
				}
				addr := net.JoinHostPort(ip, strconv.Itoa(int(port)))
				key := probeKey{base.channel, base.networkID, base.publicNetID, addr, id}
				if seen[key] {
					continue
				}
				seen[key] = true
				base.host, base.port, base.addr, base.cacheKey = ip, port, addr, key
				tasks = append(tasks, base)
			}
		}
	}
	if !in.DisableBridge {
		dialers := map[string]func(context.Context, string, string) (net.Conn, error){}
		for _, p := range bridge.SplitPeerPaths(in.BridgePeers) {
			if len(tasks) >= maxTasks {
				break
			}
			svcs, _ := e.matchBridgeServices(p.Services, target.IsZero())
			hi, _ := e.parsePeerHostname(p.Hostname, p.DisplayName)
			if len(svcs) == 0 && (len(p.Services) > 0 || !e.hostnameServiceMatches(hi.Service)) {
				continue
			}
			if p.SameHostVerified && len(svcs) > 0 && target.IsZero() {
				continue
			}
			id := p.NodeID
			if id.IsZero() {
				id = hi.NodeID
			} else if !hi.NodeID.IsZero() && hi.NodeID != id {
				continue
			}
			network, public := bridgeScope(p, networks)
			dial := dialers[network]
			if dial == nil {
				dial = e.dialerForBridge(in.HubStatus, client, network, in.BridgePeers)
				dialers[network] = dial
			}
			ports := servicePorts(svcs)
			if len(ports) == 0 {
				ports = e.portsWithMeshHost(hi, nil)
			}
			add(probeTask{
				channel: ChannelBridge, networkID: network, networkName: networks[network].name,
				publicNetID: public, displayName: firstNonEmpty(p.DisplayName, p.Hostname),
				platform: p.Platform, rttMs: p.RTTMs, dial: dial,
			}, id, cleanPeerIPs(p.IPv4s, p.IPv6s, selfIPs), ports)
		}
	}
	for _, p := range in.StandalonePeers {
		if len(tasks) >= maxTasks {
			break
		}
		hi, _ := e.parsePeerHostname(p.Hostname, p.DisplayName)
		if !e.hostnameServiceMatches(hi.Service) {
			continue
		}
		network := strings.TrimSpace(p.NetworkID)
		ips := cleanPeerIPs(nonEmptySlice(p.IPv4), nonEmptySlice(p.IPv6), selfIPs)
		add(probeTask{
			channel: ChannelStandalone, networkID: network, networkName: strings.TrimSpace(p.NetworkName),
			publicNetID: strings.TrimSpace(p.PublicNetID), displayName: firstNonEmpty(p.DisplayName, p.Hostname),
			platform: p.Platform, rttMs: p.RTTMs,
		}, hi.NodeID, ips, e.portsWithMeshHost(hi, p.Ports))
	}
	return tasks
}

// dialerForBridge constructs a dialer.Dialer automatically routing through SOCKS5
// when the hub dataplane requires userspace proxying, or directly when TUN-routed.
func (e *Engine) dialerForBridge(st *bridge.Status, cli *bridge.Client, networkID string, peers []bridge.PeerRecord) func(context.Context, string, string) (net.Conn, error) {
	if e.cfg.DialOverride != nil {
		return e.cfg.DialOverride
	}
	dCfg := dialer.Config{
		Base:   &net.Dialer{Timeout: e.probeTimeout},
		Bridge: cli,
	}
	if st != nil {
		dCfg.HubDNSAddr = st.DNSAddr
		dCfg.Bridge = nil // This snapshot already supplies the routing decision.
		if dialer.RequiresProxy(*st) {
			if cli != nil {
				dCfg.OpenProxyConn = cli.OpenSOCKS5
			} else if st.Socks5Addr != "" {
				dCfg.ProxyAddr = st.Socks5Addr
			}
			dCfg.ForceProxy = true
		}
	}
	legacy := dialer.New(dCfg)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if st != nil && len(st.Networks) > 0 {
			scope, err := bridge.ProxyScope(*st, networkID, addr, peers)
			if err != nil {
				return nil, err
			}
			if scope != "" {
				if cli == nil {
					return nil, bridge.ErrUnavailable
				}
				return dialer.New(dialer.Config{ForceProxy: true, OpenProxyConn: func(c context.Context) (net.Conn, error) { return cli.OpenSOCKS5ForNetwork(c, scope) }}).DialContext(ctx, network, addr)
			}
		}
		return legacy.DialContext(ctx, network, addr)
	}
}

// dialerForStandalone returns the per-network standalone dialer or a direct dialer.Dialer.
func (e *Engine) dialerForStandalone(networkID string) func(context.Context, string, string) (net.Conn, error) {
	if e.cfg.StandaloneDial != nil {
		if fn := e.cfg.StandaloneDial(networkID); fn != nil {
			return fn
		}
	}
	if e.cfg.DialOverride != nil {
		return e.cfg.DialOverride
	}
	return dialer.New(dialer.Config{
		Base: &net.Dialer{Timeout: e.probeTimeout},
	}).DialContext
}

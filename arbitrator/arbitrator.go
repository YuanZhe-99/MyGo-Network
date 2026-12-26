// Package arbitrator coordinates app-embedded EasyTier instances with an
// optional Easytier-MyGo hub ("App Network Assistant"), avoiding duplicate P2P
// networks whenever the hub already connects the same network (matched via
// non-reversible netkey.PublicID) while smoothly debouncing hub disconnects.
package arbitrator

import (
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netkey"
)

// DefaultDisconnectDebounce is the grace period an already-delegated network
// waits after the hub disconnects before starting its standalone EasyTier engine.
const DefaultDisconnectDebounce = 3 * time.Second

// Decision describes whether a configured EasyTier network should defer to the
// hub or run its own standalone embedded engine.
type Decision string

const (
	// DelegatedToHub means the hub already connects this network and the app
	// should keep its standalone engine paused.
	DelegatedToHub Decision = "delegated_to_hub"
	// RunStandalone means the app should run its own standalone EasyTier engine.
	RunStandalone Decision = "run_standalone"
)

// NetworkConfig describes one EasyTier network configured inside a sibling MyGo app.
// Notes: When PublicNetID is provided (precomputed by an isolated or FFI core such as
// Rust), Evaluate matches it directly so Secret never has to cross process or FFI
// boundaries. Otherwise Secret is hashed locally via netkey.EasyTierKey(Name, Secret).PublicID()
// and is never transmitted to or shared with the hub.
type NetworkConfig struct {
	ID                      string
	Name                    string
	Secret                  string
	PublicNetID             string
	KeepLegacyHostBroadcast bool
	// RequireInboundTCP prevents delegation to an outbound-only assistant.
	RequireInboundTCP bool
}

// Evaluation reports the arbitration outcome for one NetworkConfig.
type Evaluation struct {
	NetworkID             string   `json:"network_id"`
	PublicNetID           string   `json:"public_net_id"`
	Decision              Decision `json:"decision"`
	HubMatched            bool     `json:"hub_matched"`
	MatchedHubNetworkID   string   `json:"matched_hub_network_id,omitempty"`
	LegacyBroadcastActive bool     `json:"legacy_broadcast_active,omitempty"`
	DebouncePending       bool     `json:"debounce_pending,omitempty"`
}

// Options configures an Arbitrator's debounce window and clock source.
type Options struct {
	Debounce time.Duration
	Now      func() time.Time
}

// netState tracks delegation history and disconnect debounce timestamps per network.
type netState struct {
	publicID          string
	requireInbound    bool
	delegated         bool
	disconnectedSince time.Time
}

// Arbitrator evaluates sibling app network configs against live bridge.Status
// snapshots with disconnect debouncing.
type Arbitrator struct {
	mu       sync.Mutex
	debounce time.Duration
	now      func() time.Time
	states   map[string]*netState
}

// New constructs an Arbitrator with DefaultDisconnectDebounce (3s) unless overridden.
func New(opts Options) *Arbitrator {
	d := opts.Debounce
	if d <= 0 {
		d = DefaultDisconnectDebounce
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Arbitrator{
		debounce: d,
		now:      nowFn,
		states:   map[string]*netState{},
	}
}

// Evaluate compares each entry in configs against connected networks in hub
// using non-reversible PublicNetID hashes and returns deterministic decisions.
// Inputs: configs is the app's EasyTier network list; hub may be nil when offline.
// Returns: one Evaluation per entry in configs, preserving order.
// Side effects: updates per-network delegation and disconnect debounce state.
func (a *Arbitrator) Evaluate(configs []NetworkConfig, hub *bridge.Status) []Evaluation {
	now := a.now()
	hasInbound := hub != nil && (hub.CallerRouted || bridge.SupportsInboundTCP(*hub))
	a.mu.Lock()
	defer a.mu.Unlock()

	hubByPub := map[string]string{}
	inboundByPub := map[string]string{}
	if hub != nil {
		for _, n := range hub.Networks {
			if !n.Connected {
				continue
			}
			pub := strings.ToLower(strings.TrimSpace(n.PublicNetID))
			if pub == "" {
				continue
			}
			if _, known := hubByPub[pub]; !known {
				hubByPub[pub] = n.ID
			}
			if _, known := inboundByPub[pub]; !known && (n.InboundTCP || !n.CapabilitiesKnown && hasInbound) {
				inboundByPub[pub] = n.ID
			}
		}
	}

	activeKeys := make(map[string]struct{}, len(configs))
	out := make([]Evaluation, 0, len(configs))
	for _, cfg := range configs {
		pub := strings.ToLower(strings.TrimSpace(cfg.PublicNetID))
		if pub == "" {
			pub = netkey.EasyTierKey(cfg.Name, cfg.Secret).PublicID()
		}
		stateKey := cfg.ID
		if stateKey == "" {
			stateKey = pub
		}
		activeKeys[stateKey] = struct{}{}

		st := a.states[stateKey]
		if st == nil || st.publicID != pub || st.requireInbound != cfg.RequireInboundTCP {
			st = &netState{publicID: pub, requireInbound: cfg.RequireInboundTCP}
			a.states[stateKey] = st
		}

		matchedID, matched := hubByPub[pub]
		inboundID, inbound := inboundByPub[pub]
		if matched && cfg.RequireInboundTCP && !inbound {
			st.delegated = false
			st.disconnectedSince = time.Time{}
			out = append(out, Evaluation{NetworkID: cfg.ID, PublicNetID: pub, Decision: RunStandalone, HubMatched: true, MatchedHubNetworkID: matchedID, LegacyBroadcastActive: cfg.KeepLegacyHostBroadcast})
			continue
		}
		if matched {
			if cfg.RequireInboundTCP {
				matchedID = inboundID
			}
			st.disconnectedSince = time.Time{}
			if cfg.KeepLegacyHostBroadcast {
				st.delegated = false
				out = append(out, Evaluation{
					NetworkID:             cfg.ID,
					PublicNetID:           pub,
					Decision:              RunStandalone,
					HubMatched:            true,
					MatchedHubNetworkID:   matchedID,
					LegacyBroadcastActive: true,
				})
				continue
			}
			st.delegated = true
			out = append(out, Evaluation{
				NetworkID:           cfg.ID,
				PublicNetID:         pub,
				Decision:            DelegatedToHub,
				HubMatched:          true,
				MatchedHubNetworkID: matchedID,
			})
			continue
		}

		// Hub does not currently hold a connected match for this network.
		if cfg.KeepLegacyHostBroadcast || !st.delegated {
			st.delegated = false
			st.disconnectedSince = time.Time{}
			out = append(out, Evaluation{
				NetworkID:   cfg.ID,
				PublicNetID: pub,
				Decision:    RunStandalone,
				HubMatched:  false,
			})
			continue
		}

		// Previously delegated: debounce hub disconnect before spinning up standalone engine.
		if st.disconnectedSince.IsZero() {
			st.disconnectedSince = now
		}
		if now.Sub(st.disconnectedSince) < a.debounce {
			out = append(out, Evaluation{
				NetworkID:       cfg.ID,
				PublicNetID:     pub,
				Decision:        DelegatedToHub,
				HubMatched:      false,
				DebouncePending: true,
			})
			continue
		}

		st.delegated = false
		st.disconnectedSince = time.Time{}
		out = append(out, Evaluation{
			NetworkID:   cfg.ID,
			PublicNetID: pub,
			Decision:    RunStandalone,
			HubMatched:  false,
		})
	}

	for k := range a.states {
		if _, ok := activeKeys[k]; !ok {
			delete(a.states, k)
		}
	}
	return out
}

// Reset clears all tracked delegation and debounce state.
func (a *Arbitrator) Reset() {
	a.mu.Lock()
	clear(a.states)
	a.mu.Unlock()
}

// HasDebouncePending reports whether any evaluation in evals is currently waiting
// on a hub-disconnect debounce timer before promoting back to RunStandalone.
func HasDebouncePending(evals []Evaluation) bool {
	for _, ev := range evals {
		if ev.DebouncePending {
			return true
		}
	}
	return false
}

// ManagerHook returns a callback compatible with bridge.ManagerConfig.Arbitrate.
// Whenever bridge.Manager pushes a hub status update, disconnect, or idle suspend,
// the hook reads current standalone network configs from getConfigs, evaluates them
// against hub, passes the resulting decisions to apply, and returns whether any
// network has a pending disconnect debounce so Manager schedules one bounded re-check.
// Inputs: getConfigs returns the app's configured EasyTier networks; apply acts on evaluations.
// Returns: a callback returning true when at least one network is debouncing hub disconnect.
func (a *Arbitrator) ManagerHook(getConfigs func() []NetworkConfig, apply func([]Evaluation)) func(*bridge.Status) bool {
	return func(hub *bridge.Status) bool {
		if a == nil || getConfigs == nil {
			return false
		}
		evals := a.Evaluate(getConfigs(), hub)
		if apply != nil {
			apply(evals)
		}
		return HasDebouncePending(evals)
	}
}

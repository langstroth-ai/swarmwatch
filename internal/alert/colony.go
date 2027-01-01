package alert

import (
	"context"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Colony rule kinds (docs/brand/bee-inspired-design.md, internal/colony).
// The engine hands them to its Colony observer; their parameters live in
// ColonyParams, embedded in Rule.
const (
	// KindBottleneck fires per station (where hand-offs wait: an agent, a
	// workflow stage or a gate) whose tremble ratio over Window (the share
	// of hand-offs waiting longer than Wait, default the colony config)
	// reaches Threshold with at least MinQueued still waiting. The summary
	// is two-sided: add capacity at the station, slow its feeders down
	// (bee-inspired-design §3).
	KindBottleneck = "bottleneck"
	// KindRoleMix checks the colony's castes over Window (§6). Check
	// "no_reviewers" fires when at least MinQueued (default 1) proposals
	// were opened and nobody (agent or person) voted or ran a reviewer
	// turn; "single_agent" fires when one agent did at least Threshold of
	// all activity (at least MinTurns activities, two or more agents).
	KindRoleMix = "role_mix"
	// KindQueenright watches coordinator heartbeats over Window (§9), per
	// scope (workspace, workflow run). Check "lease" fires when the last
	// heartbeat is older than its lease; "reach" when the last broadcast
	// reached under Threshold of members within the lease (dilution);
	// "split_brain" when two holders heartbeat the same lease epoch.
	KindQueenright = "queenright"
	// KindGuard fires per gate and source whose nestmate false-reject rate
	// over Window (real members, devices or approved tools refused) reaches
	// Threshold, with at least MinTurns nestmate decisions (§11).
	KindGuard = "guard"
	// KindDrift fires per drift finding over Window (§11): Check
	// "unbound_host" (a host serving a workspace it is not registered in) or
	// "new_territory" (an agent with history acting in a new workspace or
	// repository).
	KindDrift = "drift"
	// KindBand watches homeostasis bands (§13), per band (Band filters one)
	// and series. Check "excursion" (default) holds while a signal is out
	// of its band; give it a "for" so it fires on sustained excursions,
	// not spikes. Check "time_in_band" fires when the share of Window in
	// band falls below Threshold.
	KindBand = "band"
	// KindStores fires when the monthly budget (colony config) is forecast
	// to run out before the month ends at the current burn (§15 winter
	// stores; plan windows already have plan_window forecast rules).
	KindStores = "stores"
	// KindMarginal fires per open run whose output per dollar over its
	// last tail fell below the colony average for its task class and that
	// has spent at least Threshold USD since its last useful output (§15
	// marginal value: it should have left the patch).
	KindMarginal = "marginal_value"
)

// ColonyParams are the parameters of the colony rule kinds. Fields not used
// by a kind are ignored.
type ColonyParams struct {
	Wait      Duration `json:"wait,omitzero"`        // bottleneck: a hand-off waiting longer trembles
	MinQueued int      `json:"min_queued,omitempty"` // bottleneck
	Station   string   `json:"station,omitempty"`    // bottleneck: only this station (kind:name)
	Check     string   `json:"check,omitempty"`      // role_mix: no_reviewers | single_agent; queenright: lease | reach | split_brain; drift; band
	Band      string   `json:"band,omitempty"`       // band: only this homeostasis band
}

// Muter decides whether an alert's notification is suppressed at now
// (internal/colony smoker windows), and records that it was.
type Muter interface {
	Muted(ctx context.Context, a store.Alert, now time.Time) (bool, error)
}

// ColonyObserver evaluates colony rule kinds (internal/colony.Service).
type ColonyObserver interface {
	Observe(ctx context.Context, r Rule, now time.Time) ([]Observation, error)
}

// colonyKinds validates each colony kind; "" means valid.
var colonyKinds = map[string]func(Rule) string{
	KindBottleneck: func(r Rule) string {
		if r.Threshold <= 0 || r.Threshold > 1 {
			return "bottleneck needs a threshold in (0,1]"
		}
		if r.Window.Duration <= 0 {
			return "bottleneck needs window"
		}
		return ""
	},
	KindRoleMix: func(r Rule) string {
		if r.Window.Duration <= 0 {
			return "role_mix needs window"
		}
		switch r.Check {
		case "no_reviewers":
		case "single_agent":
			if r.Threshold <= 0 || r.Threshold > 1 {
				return "role_mix single_agent needs a threshold in (0,1]"
			}
		default:
			return `role_mix needs check "no_reviewers" or "single_agent"`
		}
		return ""
	},
	KindGuard: func(r Rule) string {
		if r.Window.Duration <= 0 || r.Threshold <= 0 || r.Threshold > 1 {
			return "guard needs window and a threshold in (0,1]"
		}
		return ""
	},
	KindStores: func(Rule) string { return "" },
	KindMarginal: func(r Rule) string {
		if r.Window.Duration <= 0 || r.Threshold < 0 {
			return "marginal_value needs window and a non-negative threshold (USD since the last output)"
		}
		return ""
	},
	KindBand: func(r Rule) string {
		if r.Window.Duration <= 0 {
			return "band needs window"
		}
		switch r.Check {
		case "", "excursion":
		case "time_in_band":
			if r.Threshold <= 0 || r.Threshold > 1 {
				return "band time_in_band needs a threshold in (0,1]"
			}
		default:
			return `band check must be "excursion" or "time_in_band"`
		}
		return ""
	},
	KindDrift: func(r Rule) string {
		if r.Window.Duration <= 0 || (r.Check != "unbound_host" && r.Check != "new_territory") {
			return `drift needs window and check "unbound_host" or "new_territory"`
		}
		return ""
	},
	KindQueenright: func(r Rule) string {
		if r.Window.Duration <= 0 {
			return "queenright needs window"
		}
		switch r.Check {
		case "lease", "split_brain":
		case "reach":
			if r.Threshold <= 0 || r.Threshold > 1 {
				return "queenright reach needs a threshold in (0,1]"
			}
		default:
			return `queenright needs check "lease", "reach" or "split_brain"`
		}
		return ""
	},
}

// IsColonyKind reports whether kind is evaluated by the colony observer.
func IsColonyKind(kind string) bool {
	_, ok := colonyKinds[kind]
	return ok
}

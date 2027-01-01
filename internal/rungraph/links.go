package rungraph

import (
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Cross-run links (PLAN.md WS2, docs/adr/0003 "cross-session edges").
//
// Assembly is per session, but a swarm spans sessions: a CLI launched by
// another agent (`swarmwatch wrap`, TRACEPARENT), an agent answering another
// agent's message, workflow stages that run for hours on different hosts.
// Assemble therefore emits link keys — what each run provides and needs —
// and Resolve matches them by key over whatever neighbourhood the store
// hands it. Each key family has one rule:
//
//	key                   provider                          needer                              edge (evidence)              tree?
//	span:<trace>/<span>   the run owning that span           a session root whose span's parent  spawn (trace)                 yes, priority 0
//	                      (resolved by the store)            is outside its session (TRACEPARENT)
//	call:<id>             the Codex run whose spawn_agent      the session root whose records hold  spawn (explicit)              yes, 1
//	                      tool call has that call id          the spawn span with that call id
//	run:<id>              session root stamped swarmwatch.run.id   session root stamped run.parent_id   spawn (explicit)        yes, 1
//	wf:<workflow>         the workflow run                   each stage run                      stage (explicit)              yes, 2
//	msg:<message>         the turn that produced the message the turn whose trigger it is          handoff (explicit)            yes, 3
//	wfstage:<wf>/<stage>  the stage run (Meta "gate" for gates) each stage that depends on it     gate if the provider is a gate, else stage; no
//
// Every link carries a time: when the provided output was ready (a stage's
// end; a gate's opening) and when the needer claimed it. The resulting edge
// carries both, so hand-off wait is a property of handoff, stage and gate
// edges (the "tremble" signal of bee-inspired-design §3); per-turn waits stay
// queryable from the link rows themselves.
//
// New key families plug in as another rule, e.g. inferred stigmergic edges
// ("touched the same file within T") would be a family whose needers match
// providers by key plus a time window, evidence inferred.

// Key prefixes.
const (
	KeySpan    = "span:"
	KeyRun     = "run:"
	KeyCall    = "call:"
	KeyMsg     = "msg:"
	KeyWF      = "wf:"
	KeyWFStage = "wfstage:"
)

type linkRule struct {
	prefix     string
	kind       model.EdgeKind
	evidence   model.Evidence
	confidence float64
	tree       int // parent priority, lower wins; -1 = not a tree edge
	reason     string
}

var linkRules = []linkRule{
	{KeySpan, model.EdgeSpawn, model.EvidenceTrace, 1, 0, "TRACEPARENT from another session"},
	{KeyRun, model.EdgeSpawn, model.EvidenceExplicit, 1, 1, "swarmwatch.run.parent_id"},
	{KeyCall, model.EdgeSpawn, model.EvidenceExplicit, 1, 1, "spawn_agent call id"},
	{KeyWF, model.EdgeStage, model.EvidenceExplicit, 1, 2, "workflow stage"},
	{KeyMsg, model.EdgeHandoff, model.EvidenceExplicit, 1, 3, "reply to another agent's output"},
	{KeyWFStage, model.EdgeStage, model.EvidenceExplicit, 1, -1, "depends on stage"},
}

func ruleFor(key string) (linkRule, bool) {
	for _, r := range linkRules {
		if strings.HasPrefix(key, r.prefix) {
			return r, true
		}
	}
	return linkRule{}, false
}

// emitLinks lists the keys a session's runs provide and need.
func emitLinks(accs map[string]*runAcc, turns []model.Turn) []model.RunLink {
	var out []model.RunLink
	add := func(run, turn, role, key string, t time.Time, meta string) {
		out = append(out, model.RunLink{RunID: run, TurnID: turn, Role: role, Key: key, Time: t, Meta: meta})
	}
	for _, a := range accs {
		r := &a.run
		root := r.ParentID == ""
		if root {
			if a.ext != "" {
				add(r.ID, "", model.LinkProvides, KeyRun+string(a.ext), r.Start, "")
			}
			if a.extParent != "" && a.extParent != a.ext {
				add(r.ID, "", model.LinkNeeds, KeyRun+string(a.extParent), r.Start, "")
			}
			for k := range a.missing {
				add(r.ID, "", model.LinkNeeds, KeySpan+k, r.Start, "")
			}
			for id, t := range a.spawnedBy {
				if _, own := a.spawnCalls[id]; !own {
					add(r.ID, "", model.LinkNeeds, KeyCall+id, t, "")
				}
			}
		}
		for id, t := range a.spawnCalls {
			add(r.ID, "", model.LinkProvides, KeyCall+id, t, "")
		}
		wf := string(a.wfRun)
		switch {
		case wf != "" && a.stageID != "":
			stage := string(a.stageID)
			started := firstNonZero(a.stageStarted, r.Start)
			ready := a.stageEnded
			if a.stageKind == "gate" {
				ready = firstNonZero(a.gateOpened, started)
			}
			add(r.ID, "", model.LinkProvides, KeyWFStage+wf+"/"+stage, ready, string(a.stageKind))
			add(r.ID, "", model.LinkNeeds, KeyWF+wf, started, "")
			for _, dep := range strings.Split(string(a.dependsOn), ",") {
				if dep = strings.TrimSpace(dep); dep != "" && dep != stage {
					add(r.ID, "", model.LinkNeeds, KeyWFStage+wf+"/"+dep, started, "")
				}
			}
		case wf != "":
			add(r.ID, "", model.LinkProvides, KeyWF+wf, r.Start, "")
		}
	}
	for _, t := range turns {
		if t.OutputID != "" {
			ready := t.End
			if t.Open {
				ready = time.Time{}
			}
			add(t.RunID, t.ID, model.LinkProvides, KeyMsg+t.OutputID, ready, "")
		}
		if t.TriggerID != "" && (t.TriggerKind == model.TriggerAgent || t.TriggerKind == model.TriggerUnknown) {
			add(t.RunID, t.ID, model.LinkNeeds, KeyMsg+t.TriggerID, firstNonZero(t.Start, t.LastProgress), "")
		}
	}
	sortLinks(out)
	return out
}

func sortLinks(ls []model.RunLink) {
	sort.Slice(ls, func(i, j int) bool {
		a, b := ls[i], ls[j]
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		if a.Role != b.Role {
			return a.Role < b.Role
		}
		if a.RunID != b.RunID {
			return a.RunID < b.RunID
		}
		return a.TurnID < b.TurnID
	})
}

// Resolution is the outcome of matching link keys.
type Resolution struct {
	// Edges are the cross-run edges, one per (from, to, kind).
	Edges []model.Edge
	// Parents maps each needer run that found a tree parent to that parent.
	Parents map[string]string
	// Needers lists every run with at least one needs link in the input:
	// the runs whose tree parent this resolution decides (absent from
	// Parents means "no cross-run parent").
	Needers []string
}

// Resolve matches needs against provides by key and returns edges and tree
// parents. It is pure; the caller decides the neighbourhood (all links of
// the touched runs plus every link sharing a key with them, see
// store.LinkNeighbourhood).
func Resolve(links []model.RunLink) Resolution {
	providers := map[string][]model.RunLink{}
	for _, l := range links {
		if l.Role == model.LinkProvides {
			providers[l.Key] = append(providers[l.Key], l)
		}
	}
	type cand struct {
		parent string
		prio   int
	}
	best := map[string]cand{}
	needers := map[string]bool{}
	edges := map[[3]string]model.Edge{}
	for _, n := range links {
		if n.Role != model.LinkNeeds {
			continue
		}
		needers[n.RunID] = true
		rule, ok := ruleFor(n.Key)
		if !ok {
			continue
		}
		for _, p := range providers[n.Key] {
			if p.RunID == n.RunID {
				continue
			}
			kind, reason := rule.kind, rule.reason
			if rule.prefix == KeyWFStage {
				dep := n.Key[strings.LastIndex(n.Key, "/")+1:]
				reason = "depends on stage " + dep
				if p.Meta == "gate" {
					kind, reason = model.EdgeGate, "blocked by gate "+dep
				}
			}
			e := model.Edge{From: p.RunID, To: n.RunID, Kind: kind, Evidence: rule.evidence,
				Confidence: rule.confidence, Reason: reason, ReadyAt: p.Time, ClaimedAt: n.Time}
			if !p.Time.IsZero() && !n.Time.IsZero() {
				e.WaitMS = nonNeg(n.Time.Sub(p.Time).Milliseconds())
			}
			k := [3]string{e.From, e.To, string(e.Kind)}
			// Several hand-offs between the same two runs: keep the earliest
			// claim (stable under reordering).
			if old, ok := edges[k]; !ok || earlierClaim(e, old) {
				edges[k] = e
			}
			if rule.tree >= 0 {
				c, ok := best[n.RunID]
				if !ok || rule.tree < c.prio || (rule.tree == c.prio && p.RunID < c.parent) {
					best[n.RunID] = cand{p.RunID, rule.tree}
				}
			}
		}
	}
	res := Resolution{Parents: map[string]string{}}
	for child, c := range best {
		res.Parents[child] = c.parent
	}
	breakCycles(res.Parents)
	for _, e := range edges {
		res.Edges = append(res.Edges, e)
	}
	sort.Slice(res.Edges, func(i, j int) bool {
		a, b := res.Edges[i], res.Edges[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.To != b.To {
			return a.To < b.To
		}
		return a.Kind < b.Kind
	})
	for r := range needers {
		res.Needers = append(res.Needers, r)
	}
	sort.Strings(res.Needers)
	return res
}

func earlierClaim(a, b model.Edge) bool {
	if !a.ClaimedAt.Equal(b.ClaimedAt) {
		return a.ClaimedAt.Before(b.ClaimedAt)
	}
	return a.ReadyAt.Before(b.ReadyAt)
}

// breakCycles drops the parent of one run on every cycle (the one with the
// smallest id), so the run tree stays a forest whatever the sources claim.
func breakCycles(parents map[string]string) {
	children := make([]string, 0, len(parents))
	for c := range parents {
		children = append(children, c)
	}
	sort.Strings(children)
	for _, start := range children {
		seen := map[string]bool{}
		for cur := start; cur != ""; cur = parents[cur] {
			if seen[cur] {
				// cur is on a cycle: drop the smallest member's parent.
				minID := cur
				for x := parents[cur]; x != cur; x = parents[x] {
					if x < minID {
						minID = x
					}
				}
				delete(parents, minID)
				break
			}
			seen[cur] = true
		}
	}
}

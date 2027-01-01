package rungraph

import (
	"sort"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// RunMetrics are the derived per-run metrics of a tree (DESIGN.md §5.2).
type RunMetrics struct {
	RunID    string `json:"run_id"`
	Depth    int    `json:"depth"`    // root = 0
	FanOut   int    `json:"fan_out"`  // direct children in the tree
	Subtree  int    `json:"subtree"`  // runs below this one
	Critical bool   `json:"critical"` // on the critical path
	SelfMS   int64  `json:"self_ms"`  // wall time of the run itself
	TotalMS  int64  `json:"total_ms"` // span from the run's start to its subtree's last end
	OnPathMS int64  `json:"on_path_ms,omitempty"`
	// Self usage is the run's own; total adds every descendant's.
	SelfUsage  model.Usage `json:"self_usage"`
	TotalUsage model.Usage `json:"total_usage"`
}

// PathSegment is one stretch of the critical path: the run that was the
// bottleneck between Start and End.
type PathSegment struct {
	RunID string    `json:"run_id"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// TreeMetrics are the derived metrics of one run tree.
type TreeMetrics struct {
	RootID    string `json:"root_id"`
	Runs      int    `json:"runs"`
	Depth     int    `json:"depth"` // deepest run's depth
	MaxFanOut int    `json:"max_fan_out"`
	Wall      int64  `json:"wall_ms"` // root start → last end in the tree
	// CriticalPath is the chain of runs that determined when the tree
	// finished, in time order. Its segments tile the tree's wall time; a
	// parent appears between children when it was working itself.
	CriticalPath []PathSegment `json:"critical_path"`
	PerRun       []RunMetrics  `json:"per_run"`
}

// Analyze derives depth, fan-out, the critical path and self vs total
// usage for one tree. The tree structure is each run's ParentID (spawn and
// stage edges, in-session or cross-session, as the store keeps it). Pure.
func Analyze(runs []model.Run) TreeMetrics {
	byID := make(map[string]*model.Run, len(runs))
	for i := range runs {
		byID[runs[i].ID] = &runs[i]
	}
	children := map[string][]string{}
	var roots []string
	for _, r := range runs {
		if r.ParentID != "" && byID[r.ParentID] != nil && r.ParentID != r.ID {
			children[r.ParentID] = append(children[r.ParentID], r.ID)
		} else {
			roots = append(roots, r.ID)
		}
	}
	for _, c := range children {
		sort.Strings(c)
	}
	sort.Strings(roots)
	tm := TreeMetrics{Runs: len(runs)}
	if len(roots) == 0 {
		return tm
	}
	tm.RootID = roots[0]

	metrics := map[string]*RunMetrics{}
	var walk func(id string, depth int, seen map[string]bool) *RunMetrics
	walk = func(id string, depth int, seen map[string]bool) *RunMetrics {
		r := byID[id]
		m := &RunMetrics{RunID: id, Depth: depth, SelfUsage: r.Usage, TotalUsage: r.Usage}
		metrics[id] = m
		seen[id] = true
		m.SelfMS = durMS(r.Start, r.End)
		end := r.End
		for _, c := range children[id] {
			if seen[c] {
				continue
			}
			cm := walk(c, depth+1, seen)
			m.FanOut++
			m.Subtree += 1 + cm.Subtree
			m.TotalUsage.Add(cm.TotalUsage)
			if ce := byID[c].Start.Add(time.Duration(cm.TotalMS) * time.Millisecond); ce.After(end) {
				end = ce
			}
		}
		m.TotalMS = durMS(r.Start, end)
		tm.Depth = max(tm.Depth, depth)
		tm.MaxFanOut = max(tm.MaxFanOut, m.FanOut)
		return m
	}
	seen := map[string]bool{}
	for _, root := range roots {
		walk(root, 0, seen)
	}
	rootRun := byID[tm.RootID]
	tm.Wall = metrics[tm.RootID].TotalMS

	// Critical path: walk back from the tree's end. At each run, the
	// latest-finishing child that ended before the cursor was the
	// bottleneck for that stretch; recurse into it, then continue before
	// its start. Gaps belong to the run itself. Sequential workflow stages
	// (siblings under the workflow run) chain naturally: each stage that
	// ended before the next began is visited in turn.
	treeEnd := rootRun.Start.Add(time.Duration(tm.Wall) * time.Millisecond)
	var segs []PathSegment
	var crit func(id string, until time.Time, depth int)
	crit = func(id string, until time.Time, depth int) {
		r := byID[id]
		cursor := until
		kids := append([]string(nil), children[id]...)
		sort.Slice(kids, func(i, j int) bool {
			ei, ej := subtreeEnd(byID, metrics, kids[i]), subtreeEnd(byID, metrics, kids[j])
			if !ei.Equal(ej) {
				return ei.After(ej)
			}
			return kids[i] < kids[j]
		})
		for _, c := range kids {
			if depth > 256 {
				break
			}
			ce := subtreeEnd(byID, metrics, c)
			cs := byID[c].Start
			if ce.After(cursor) {
				ce = cursor
			}
			if !cs.Before(cursor) || ce.Before(r.Start) {
				continue
			}
			if ce.Before(cursor) {
				segs = append(segs, PathSegment{RunID: id, Start: ce, End: cursor})
			}
			crit(c, ce, depth+1)
			cursor = cs
		}
		if cursor.After(r.Start) {
			segs = append(segs, PathSegment{RunID: id, Start: r.Start, End: cursor})
		}
	}
	crit(tm.RootID, treeEnd, 0)
	sort.Slice(segs, func(i, j int) bool { return segs[i].Start.Before(segs[j].Start) })
	tm.CriticalPath = mergeSegments(segs)
	for _, s := range tm.CriticalPath {
		if m := metrics[s.RunID]; m != nil {
			m.Critical = true
			m.OnPathMS += durMS(s.Start, s.End)
		}
	}
	for _, r := range runs {
		if m := metrics[r.ID]; m != nil {
			tm.PerRun = append(tm.PerRun, *m)
		}
	}
	return tm
}

func subtreeEnd(byID map[string]*model.Run, metrics map[string]*RunMetrics, id string) time.Time {
	return byID[id].Start.Add(time.Duration(metrics[id].TotalMS) * time.Millisecond)
}

func mergeSegments(segs []PathSegment) []PathSegment {
	out := []PathSegment{}
	for _, s := range segs {
		if !s.End.After(s.Start) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].RunID == s.RunID && !s.Start.After(out[n-1].End) {
			if s.End.After(out[n-1].End) {
				out[n-1].End = s.End
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func durMS(start, end time.Time) int64 {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

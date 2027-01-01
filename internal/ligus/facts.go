// Package ligus reads Ligus into swarmwatch (DESIGN.md §6.3). Ligus is
// short for ligustica (Apis mellifera ligustica, the Italian honeybee); it is
// one source among many and never required.
//
// The only input is Ligus's own content-free facts export
// (`ligus facts export --jsonl`, schema ligus.facts.v1). This package never
// opens Ligus's database, never reads or re-folds its signed event log, and
// never feeds Ligus authorization: what Ligus chose to export is all that
// swarmwatch sees.
package ligus

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// swarmwatch reads Ligus only through Ligus's own content-free facts export
// (`ligus facts export --jsonl`, schema ligus.facts.v1): ids, enums,
// numbers and timestamps, one JSON object per line. It never opens Ligus's
// database, never decrypts or re-folds its signed log, and never feeds
// Ligus authorization. The statuses on state facts (a proposal's status, a
// workflow's) are the ones Ligus's own fold derived; they are taken as is.

// FactsSchema is the only facts schema this reader understands. A line with
// any other schema stops the read (fail closed): a future schema may carry
// fields this reader would mishandle.
const FactsSchema = "ligus.facts.v1"

// ErrUnknownSchema is returned for a line whose schema is not FactsSchema.
var ErrUnknownSchema = errors.New("ligus facts: unknown schema")

// Fact kinds of ligus.facts.v1.
const (
	// Measurements, recorded by the device that ran the turn.
	FactTurn      = "turn"
	FactTouch     = "touch"
	FactProgress  = "progress"
	FactEdgeWait  = "edgeWait"
	FactRouteStop = "routeStop"
	FactToolCall  = "toolCall"
	// Device-local guard signals.
	FactGuardSignal = "guardSignal"
	// State facts: what the exporting device's projection says now.
	FactReply         = "reply"
	FactProposal      = "proposal"
	FactWorkflowRun   = "workflowRun"
	FactWorkflowStage = "workflowStage"
	FactAgent         = "agent"
	FactHost          = "host"
	FactLease         = "lease"
	// The last line of an export: where the next one resumes.
	FactCursor = "cursor"
)

// Fact is one ligus.facts.v1 line.
type Fact struct {
	Schema     string                     `json:"schema"`
	Seq        int64                      `json:"seq"`
	TimeUnixMs int64                      `json:"timeUnixMs"`
	Kind       string                     `json:"kind"`
	Attributes map[string]json.RawMessage `json:"attributes"`

	// notAfterMs caps the fact's times (ClampFuture); 0 = no cap.
	notAfterMs int64
}

// ClampFuture caps the fact's time and its millisecond attributes at now:
// a clock ahead of the reader's (or a hostile export) must not date rows in
// the future. The mapper measures retention from the latest fact time, so
// one far-future line would otherwise prune every finished turn and decided
// proposal from its state, and a far-future row would never be pruned.
func (f *Fact) ClampFuture(now time.Time) {
	n := now.UnixMilli()
	f.notAfterMs = n
	if f.TimeUnixMs > n {
		f.TimeUnixMs = n
	}
}

// DecodeFact parses one line, failing closed on an unknown schema.
func DecodeFact(line []byte) (Fact, error) {
	var f Fact
	if err := json.Unmarshal(line, &f); err != nil {
		return Fact{}, fmt.Errorf("ligus facts: %w", err)
	}
	if f.Schema != FactsSchema {
		return Fact{}, fmt.Errorf("%w %q", ErrUnknownSchema, f.Schema)
	}
	return f, nil
}

// At is when the fact was recorded (measurements) or observed (state).
func (f Fact) At() time.Time { return time.UnixMilli(f.TimeUnixMs).UTC() }

// str returns a string attribute ("" when absent or not a string).
func (f Fact) str(k string) string {
	var s string
	if raw, ok := f.Attributes[k]; !ok || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// num returns a finite number attribute (0 when absent or not a number).
func (f Fact) num(k string) float64 {
	var v float64
	if raw, ok := f.Attributes[k]; !ok || json.Unmarshal(raw, &v) != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// int returns a non-negative integer attribute (clamped; 0 when absent).
func (f Fact) int(k string) int64 {
	v := f.num(k)
	switch {
	case v <= 0:
		return 0
	case v >= math.MaxInt64/2:
		return math.MaxInt64 / 2
	}
	return int64(v)
}

// has reports whether the attribute is present.
func (f Fact) has(k string) bool { _, ok := f.Attributes[k]; return ok }

// flag returns a boolean attribute (false when absent or not a bool).
func (f Fact) flag(k string) bool {
	var b bool
	if raw, ok := f.Attributes[k]; !ok || json.Unmarshal(raw, &b) != nil {
		return false
	}
	return b
}

// strs returns a string-array attribute (non-strings dropped).
func (f Fact) strs(k string) []string {
	var vs []any
	if raw, ok := f.Attributes[k]; !ok || json.Unmarshal(raw, &vs) != nil {
		return nil
	}
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ms returns a unix-millisecond attribute as a time (zero when absent or
// implausible: before 2000).
func (f Fact) ms(k string) time.Time {
	v := f.int(k)
	if v < 946_684_800_000 {
		return time.Time{}
	}
	if f.notAfterMs > 0 && v > f.notAfterMs {
		v = f.notAfterMs
	}
	return time.UnixMilli(v).UTC()
}

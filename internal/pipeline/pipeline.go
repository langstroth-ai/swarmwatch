// Package pipeline wires the ingest stages together:
//
//	OTLP pdata -> normalize -> redact -> store (+ billing accounts, host liveness) -> run-graph assembly
//
// It implements ingest.Sink, so the receiver, the fixture replayer and
// tests all drive it the same way.
//
// Assembly is synchronous by default (every Write reassembles the sessions
// it touched before returning), which is what replay and tests want. With
// Debounce set, Write only marks sessions dirty and Run assembles each dirty
// session once per tick, so a long session receiving many small batches is
// not reassembled once per batch (PLAN.md WS2). Sessions whose assembly is
// expensive are additionally backed off. Run also evaluates stalls on its
// own ticker, so a stall appears even when no data arrives.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/normalize"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/rungraph"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Defaults for the background loop.
const (
	DefaultEvalEvery  = 15 * time.Second
	DefaultScrapeStep = 30 * time.Second
	// MaxBackoff bounds how long an expensive session's reassembly may be
	// deferred.
	MaxBackoff = 30 * time.Second
	// backoffFactor: a session that took d to assemble waits factor×d
	// before its next assembly, capping assembly at ~1/factor of a core.
	backoffFactor = 10
	// queueRejoinWindow is how far back the evaluator re-runs the inferred
	// endpoint queue join, to pick up scrapes that arrived after assembly.
	queueRejoinWindow = 15 * time.Minute
)

// Pipeline is an ingest.Sink that persists and assembles everything it
// receives.
type Pipeline struct {
	Store  store.Store
	Policy redact.Policy
	Log    *slog.Logger

	// Debounce > 0 turns on debounced assembly (see the package doc); Run
	// must then be running.
	Debounce time.Duration
	// Stall is the stall evaluator's policy (rungraph.DefaultStallPolicy
	// from New).
	Stall rungraph.StallPolicy
	// EvalEvery is the stall evaluation interval in Run.
	EvalEvery time.Duration
	// EndpointAliases maps an inference server address ("host:port", as on
	// model-call spans) to its scrape-target name.
	EndpointAliases map[string]string
	// ScrapeStep is how long one scrape sample of an endpoint's queue gauge
	// is assumed to hold.
	ScrapeStep time.Duration
	// Now is the clock (tests override it).
	Now func() time.Time
	// Calibration, when set, receives the self-reports and claims carried
	// as swarmwatch.self_report.* / swarmwatch.claim.* attributes on
	// ingested records (claims.FromBatch). New sets it when st keeps
	// calibration data; set it explicitly when st is a wrapper.
	Calibration store.CalibrationStore
	// Queue, when set, is the persisted assembly queue: assembly clears a
	// session's mark after rebuilding it, and Recover requeues what a crash
	// left. New sets it when st implements it; set it explicitly when st is
	// a wrapper.
	Queue store.PendingStore
	// Admit, when set, is asked before every write; an error refuses the
	// batch before the store is touched (e.g. the disk is nearly full).
	Admit func() error

	// asmMu serialises assembly per process. Assembly re-reads a whole
	// session, so two concurrent passes over one session would race on
	// ReplaceGraph; a global lock is simplest and fast enough for the local
	// tier. The hub tier partitions by session instead.
	asmMu sync.Mutex

	mu    sync.Mutex
	dirty map[store.SessionRef]bool
	after map[store.SessionRef]time.Time // backoff: not before
}

// New returns a pipeline over st with synchronous assembly.
func New(st store.Store, policy redact.Policy, log *slog.Logger) *Pipeline {
	if log == nil {
		log = slog.Default()
	}
	cal, _ := st.(store.CalibrationStore)
	pend, _ := st.(store.PendingStore)
	return &Pipeline{Store: st, Policy: policy, Log: log, Stall: rungraph.DefaultStallPolicy(),
		EvalEvery: DefaultEvalEvery, ScrapeStep: DefaultScrapeStep, Now: time.Now, Calibration: cal, Queue: pend}
}

func (p *Pipeline) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// MaxClockSkew is how far ahead of receive time a record may be stamped.
// Later times are clamped to receive time: retention prunes by age, so a
// far-future row would otherwise be kept forever and keep its run active.
const MaxClockSkew = 10 * time.Minute

func clampFuture(b *model.Batch, now time.Time) {
	limit := now.Add(MaxClockSkew)
	clamp := func(t *time.Time) {
		if t.After(limit) {
			*t = now
		}
	}
	for i := range b.Spans {
		clamp(&b.Spans[i].Start)
		clamp(&b.Spans[i].End)
	}
	for i := range b.Events {
		clamp(&b.Events[i].Time)
	}
	for i := range b.Metrics {
		clamp(&b.Metrics[i].Time)
	}
}

// ConsumeTraces implements ingest.Sink.
func (p *Pipeline) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	return p.Write(ctx, normalize.TracesBatch(td))
}

// ConsumeMetrics implements ingest.Sink.
func (p *Pipeline) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	return p.Write(ctx, model.Batch{Metrics: normalize.Metrics(md)})
}

// ConsumeLogs implements ingest.Sink.
func (p *Pipeline) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	return p.Write(ctx, model.Batch{Events: normalize.Logs(ld)})
}

// Write redacts, stores and assembles an already-normalised batch. Scrapers
// and exporters that produce model records directly call this.
func (p *Pipeline) Write(ctx context.Context, b model.Batch) error {
	if b.Empty() {
		return nil
	}
	if p.Admit != nil {
		if err := p.Admit(); err != nil {
			return err
		}
	}
	clampFuture(&b, p.now())
	sightings := p.Policy.Apply(&b)
	refs, err := p.Store.WriteBatch(ctx, b)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := p.Store.RecordBillingSightings(ctx, sightings); err != nil {
		return fmt.Errorf("billing accounts: %w", err)
	}
	if p.Calibration != nil {
		if rs := claims.FromBatch(b); len(rs) > 0 {
			if err := claims.Record(ctx, p.Calibration, rs); err != nil {
				return fmt.Errorf("self-reports: %w", err)
			}
		}
	}
	if hs := hostLiveness(b.Events); len(hs) > 0 {
		if err := p.Store.RecordHostLiveness(ctx, hs); err != nil {
			return fmt.Errorf("host liveness: %w", err)
		}
	}
	refs = withSession(refs)
	if len(refs) == 0 {
		return nil
	}
	if p.Debounce > 0 {
		p.mu.Lock()
		if p.dirty == nil {
			p.dirty = map[store.SessionRef]bool{}
		}
		for _, r := range refs {
			p.dirty[r] = true
		}
		p.mu.Unlock()
		return nil
	}
	return p.AssembleSessions(ctx, refs)
}

// withSession drops refs without a session id. Records a runtime emits
// outside any session (Codex api_request before the conversation starts,
// process-level logs) are stored but not assembled: grouped together they
// would form one ever-growing "<runtime>||main" run.
func withSession(refs []store.SessionRef) []store.SessionRef {
	out := refs[:0]
	for _, r := range refs {
		if r.SessionID != "" {
			out = append(out, r)
		}
	}
	return out
}

// attrIngestSource is the authenticating token's source (= ingest.AttrIngestSource).
const attrIngestSource = "swarmwatch.ingest.source"

// hostLiveness extracts heartbeats and offline marks. Only explicit
// swarmwatch.host.* events register a host: a host that never heartbeats
// must not look offline because its last sighting is old.
func hostLiveness(events []model.Event) []model.HostLiveness {
	var out []model.HostLiveness
	for _, e := range events {
		host := e.Attributes[rungraph.AttrHostID]
		if host == "" {
			host = e.Attributes["host.id"]
		}
		src := e.Attributes[attrIngestSource]
		switch e.Name {
		case rungraph.EventHostHeartbeat:
			out = append(out, model.HostLiveness{HostID: host, LastSeen: e.Time, Source: src})
		case rungraph.EventHostOffline:
			out = append(out, model.HostLiveness{HostID: host, OfflineAt: e.Time, Source: src})
		}
	}
	return out
}

// Assemble rebuilds one session's run graph from the store, then its
// cross-run edges.
func (p *Pipeline) Assemble(ctx context.Context, ref store.SessionRef) error {
	return p.AssembleSessions(ctx, []store.SessionRef{ref})
}

// AssembleSessions rebuilds the given sessions, then runs the cross-run
// pass once over all of them.
func (p *Pipeline) AssembleSessions(ctx context.Context, refs []store.SessionRef) error {
	_, err := p.assembleSessions(ctx, refs)
	return err
}

// assembleSessions is AssembleSessions that also returns the sessions that
// failed. A session that fails does not stop the others: with the
// persisted queue it is retried on every pass and every start, so stopping
// at it would stop assembly for good.
func (p *Pipeline) assembleSessions(ctx context.Context, refs []store.SessionRef) ([]store.SessionRef, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	p.asmMu.Lock()
	defer p.asmMu.Unlock()
	refs, err := p.withExitTargets(ctx, refs)
	if err != nil {
		return refs, err
	}
	var failed, done []store.SessionRef
	var errs []error
	for _, ref := range refs {
		start := time.Now()
		if err := p.assembleOne(ctx, ref); err != nil {
			failed = append(failed, ref)
			errs = append(errs, fmt.Errorf("assemble %s/%s: %w", ref.Runtime, ref.SessionID, err))
			if ctx.Err() != nil {
				failed = append(failed, refs[len(done)+len(failed):]...)
				break
			}
			continue
		}
		done = append(done, ref)
		if p.Debounce > 0 {
			if d := time.Since(start) * backoffFactor; d > p.Debounce {
				p.mu.Lock()
				if p.after == nil {
					p.after = map[store.SessionRef]time.Time{}
				}
				p.after[ref] = time.Now().Add(min(d, MaxBackoff))
				p.mu.Unlock()
			}
		}
	}
	if len(done) > 0 {
		if err := p.link(ctx, done); err != nil {
			return refs, errors.Join(append(errs, err)...)
		}
	}
	return failed, errors.Join(errs...)
}

func (p *Pipeline) assembleOne(ctx context.Context, ref store.SessionRef) error {
	var seq int64
	if p.Queue != nil {
		var err error
		if seq, err = p.Queue.PendingSeq(ctx, ref); err != nil {
			return fmt.Errorf("pending seq: %w", err)
		}
	}
	if err := p.rebuild(ctx, ref); err != nil {
		return err
	}
	if seq > 0 {
		// Only the generation read above: a write since then keeps the
		// session pending for the next pass.
		if err := p.Queue.ClearPending(ctx, ref, seq); err != nil {
			return fmt.Errorf("clear pending: %w", err)
		}
	}
	return nil
}

// Recover requeues every session a previous process stored but did not
// assemble (a crash, or a kill inside the debounce window). With Debounce
// it marks them dirty for Run; otherwise it assembles them now. Assembly
// is idempotent, so recovering twice is harmless.
func (p *Pipeline) Recover(ctx context.Context) (int, error) {
	if p.Queue == nil {
		return 0, nil
	}
	ps, err := p.Queue.PendingSessions(ctx)
	if err != nil || len(ps) == 0 {
		return 0, err
	}
	refs := make([]store.SessionRef, len(ps))
	for i, x := range ps {
		refs[i] = x.Ref
	}
	if p.Debounce > 0 {
		p.mu.Lock()
		if p.dirty == nil {
			p.dirty = map[store.SessionRef]bool{}
		}
		for _, r := range refs {
			p.dirty[r] = true
		}
		p.mu.Unlock()
		return len(refs), nil
	}
	return len(refs), p.AssembleSessions(ctx, refs)
}

// withExitTargets adds, for every wrap exit session in refs (runtime
// swarmwatch-wrap, session = the wrap's run id), the sessions whose runs
// carry that run id, so an exit that arrives after the runtime's own
// records still closes its run. It runs under asmMu: a session assembled
// concurrently either already provides the key or reads the exit itself.
func (p *Pipeline) withExitTargets(ctx context.Context, refs []store.SessionRef) ([]store.SessionRef, error) {
	seen := map[store.SessionRef]bool{}
	for _, r := range refs {
		seen[r] = true
	}
	out := refs
	for _, r := range refs {
		if r.Runtime != model.RuntimeWrap {
			continue
		}
		targets, err := p.Store.SessionsProviding(ctx, rungraph.KeyRun+r.SessionID)
		if err != nil {
			return refs, fmt.Errorf("exit targets: %w", err)
		}
		for _, t := range targets {
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	return out, nil
}

// applyExits applies the wrap exit records of the run ids a session
// provides (rungraph.ApplyExit).
func (p *Pipeline) applyExits(ctx context.Context, res *rungraph.Result) error {
	for _, id := range rungraph.ExternalRunIDs(*res) {
		_, events, _, err := p.Store.SessionRecords(ctx, store.SessionRef{Runtime: model.RuntimeWrap, SessionID: id})
		if err != nil {
			return fmt.Errorf("exit records: %w", err)
		}
		var last rungraph.Exit
		for _, ev := range events {
			if x, ok := rungraph.ExitFromEvent(ev); ok && x.Time.After(last.Time) {
				last = x
			}
		}
		rungraph.ApplyExit(res, last)
	}
	return nil
}

func (p *Pipeline) rebuild(ctx context.Context, ref store.SessionRef) error {
	spans, events, ids, err := p.Store.SessionRecords(ctx, ref)
	if err != nil {
		return err
	}
	res := rungraph.Assemble(spans, events)
	if ref.Runtime != model.RuntimeWrap {
		if err := p.applyExits(ctx, &res); err != nil {
			return err
		}
	}
	p.aliasEndpoints(res.Turns, res.States)
	if err := p.joinQueues(ctx, res.Turns); err != nil {
		return err
	}
	g := store.Graph{Runs: res.Runs, Edges: res.Edges, SpanRun: res.SpanRun, EventRun: make(map[string]string, len(res.EventRun)),
		Turns: res.Turns, Links: res.Links, States: res.States}
	for i, run := range res.EventRun {
		g.EventRun[ids[i]] = run
	}
	return p.Store.ReplaceGraph(ctx, ref, g)
}

// link is the cross-run pass over the neighbourhood of refs.
func (p *Pipeline) link(ctx context.Context, refs []store.SessionRef) error {
	set, err := p.Store.LinkNeighbourhood(ctx, refs)
	if err != nil {
		return fmt.Errorf("link neighbourhood: %w", err)
	}
	if len(set.Links) == 0 {
		// Nothing links these sessions to others (links only grow with
		// their append-only records, so there is nothing stale to clear).
		return nil
	}
	res := rungraph.Resolve(set.Links)
	if err := p.Store.ApplyCrossLinks(ctx, set.Runs, res.Edges, res.Parents); err != nil {
		return fmt.Errorf("cross links: %w", err)
	}
	return nil
}

func (p *Pipeline) aliasEndpoints(turns []model.Turn, states []model.RunState) {
	if len(p.EndpointAliases) == 0 {
		return
	}
	for i := range turns {
		if a, ok := p.EndpointAliases[turns[i].Endpoint]; ok {
			turns[i].Endpoint = a
		}
	}
	for i := range states {
		if a, ok := p.EndpointAliases[states[i].Endpoint]; ok {
			states[i].Endpoint = a
		}
	}
}

// joinQueues runs the inferred turn ↔ endpoint queue join for turns that
// hit a known endpoint.
func (p *Pipeline) joinQueues(ctx context.Context, turns []model.Turn) error {
	var from, to time.Time
	for _, t := range turns {
		if t.Endpoint == "" || t.Start.IsZero() {
			continue
		}
		if from.IsZero() || t.Start.Before(from) {
			from = t.Start
		}
		if end := firstNonZero(t.End, t.LastProgress, t.Start); end.After(to) {
			to = end
		}
	}
	if from.IsZero() {
		return nil
	}
	step := p.ScrapeStep
	if step <= 0 {
		step = DefaultScrapeStep
	}
	pts, err := p.Store.MetricPointsBetween(ctx, rungraph.DeferredMetrics, from.Add(-step), to)
	if err != nil {
		return fmt.Errorf("endpoint samples: %w", err)
	}
	samples := map[string][]rungraph.LoadSample{}
	for _, m := range pts {
		ep := m.Labels["endpoint"]
		samples[ep] = append(samples[ep], rungraph.LoadSample{At: m.Time, Deferred: m.Value})
	}
	rungraph.JoinEndpointQueue(turns, samples, step)
	return nil
}

// Flush assembles every dirty session that is not backed off.
func (p *Pipeline) Flush(ctx context.Context) error {
	return p.flush(ctx, false)
}

func (p *Pipeline) flush(ctx context.Context, all bool) error {
	p.mu.Lock()
	now := time.Now()
	var due []store.SessionRef
	for r := range p.dirty {
		if !all && now.Before(p.after[r]) {
			continue
		}
		due = append(due, r)
		delete(p.dirty, r)
		delete(p.after, r)
	}
	p.mu.Unlock()
	sort.Slice(due, func(i, j int) bool {
		if due[i].Runtime != due[j].Runtime {
			return due[i].Runtime < due[j].Runtime
		}
		return due[i].SessionID < due[j].SessionID
	})
	if failed, err := p.assembleSessions(ctx, due); err != nil {
		// Keep the failed ones dirty so the next tick retries.
		p.mu.Lock()
		retry := time.Now().Add(MaxBackoff) // a failing session is not retried every tick
		for _, r := range failed {
			p.dirty[r] = true
			if p.after == nil {
				p.after = map[store.SessionRef]time.Time{}
			}
			p.after[r] = retry
		}
		p.mu.Unlock()
		return err
	}
	return nil
}

// Pending reports how many sessions are waiting for assembly.
func (p *Pipeline) Pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.dirty)
}

// Run drives debounced assembly and stall evaluation until ctx ends, then
// assembles whatever is still dirty.
func (p *Pipeline) Run(ctx context.Context) {
	tick := p.Debounce
	if tick <= 0 {
		tick = time.Second
	}
	every := p.EvalEvery
	if every <= 0 {
		every = DefaultEvalEvery
	}
	asm := time.NewTicker(tick)
	defer asm.Stop()
	eval := time.NewTicker(every)
	defer eval.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := p.flush(context.WithoutCancel(ctx), true); err != nil {
				p.Log.Error("final assembly", "err", err)
			}
			return
		case <-asm.C:
			if err := p.Flush(ctx); err != nil {
				p.Log.Error("assembly", "err", err)
			}
		case <-eval.C:
			if err := p.EvaluateStalls(ctx); err != nil {
				p.Log.Error("stall evaluation", "err", err)
			}
		}
	}
}

// EvaluateStalls runs the stall evaluator once over open work and replaces
// the verdict set; it also re-runs the inferred queue join for recent
// turns, picking up scrapes that arrived after their turns were assembled.
func (p *Pipeline) EvaluateStalls(ctx context.Context) error {
	p.asmMu.Lock()
	defer p.asmMu.Unlock()
	now := p.now()
	if err := p.rejoinQueues(ctx, now); err != nil {
		return err
	}
	w, err := p.Store.OpenWork(ctx)
	if err != nil {
		return err
	}
	snap := rungraph.Snapshot{Now: now, Runs: w.Runs, Turns: w.Turns,
		Hosts: map[string]model.HostLiveness{}, Endpoints: map[string]rungraph.EndpointLoad{}}
	for _, h := range w.Hosts {
		snap.Hosts[h.HostID] = h
	}
	step := p.ScrapeStep
	if step <= 0 {
		step = DefaultScrapeStep
	}
	pts, err := p.Store.MetricPointsBetween(ctx, rungraph.DeferredMetrics, now.Add(-2*step), now)
	if err != nil {
		return err
	}
	for _, m := range pts { // oldest first: the latest sample wins
		ep := m.Labels["endpoint"]
		snap.Endpoints[ep] = rungraph.EndpointLoad{Endpoint: ep, Deferred: m.Value, At: m.Time}
	}
	return p.Store.ReplaceStalls(ctx, rungraph.Evaluate(p.Stall, snap))
}

func (p *Pipeline) rejoinQueues(ctx context.Context, now time.Time) error {
	turns, err := p.Store.Turns(ctx, store.TurnFilter{Endpoint: "*", Since: now.Add(-queueRejoinWindow), Limit: 10000})
	if err != nil {
		return err
	}
	var cand []model.Turn
	for _, t := range turns {
		if t.QueueEvidence != model.EvidenceExplicit {
			cand = append(cand, t)
		}
	}
	if len(cand) == 0 {
		return nil
	}
	before := make(map[string]int64, len(cand))
	for _, t := range cand {
		if t.QueueMS != nil {
			before[t.ID] = *t.QueueMS
		} else {
			before[t.ID] = -1
		}
	}
	if err := p.joinQueues(ctx, cand); err != nil {
		return err
	}
	var changed []model.Turn
	for _, t := range cand {
		if t.QueueMS != nil && *t.QueueMS != before[t.ID] {
			changed = append(changed, t)
		}
	}
	return p.Store.UpdateTurnQueues(ctx, changed)
}

func firstNonZero(ts ...time.Time) time.Time {
	for _, t := range ts {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

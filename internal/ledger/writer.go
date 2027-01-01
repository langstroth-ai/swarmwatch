package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Writer turns stored sessions into ledger rows. It is safe for concurrent
// use; WriteSession calls for one session are serialised.
type Writer struct {
	Store    store.Store
	Cost     store.Cost
	Prices   *cost.PriceTable
	Config   *cost.Config
	Declared []Declared
	Log      *slog.Logger
	// Interval is how often Run drains dirty sessions (default 2s).
	Interval time.Duration
	// Now is the clock (tests); nil = time.Now.
	Now func() time.Time

	mu    sync.Mutex // guards dirty
	dirty map[store.SessionRef]bool
	once  sync.Once
	wmu   sync.Mutex // serialises writes (reconcile reads then appends)
}

// ErrNoCostStore is returned when the backend lacks store.Cost.
var ErrNoCostStore = errors.New("ledger: store does not implement store.Cost")

// New returns a writer over st, which must also implement store.Cost.
func New(st store.Store, prices *cost.PriceTable, cfg *cost.Config, declared []Declared, log *slog.Logger) (*Writer, error) {
	cs, ok := st.(store.Cost)
	if !ok {
		return nil, ErrNoCostStore
	}
	if log == nil {
		log = slog.Default()
	}
	if prices == nil {
		var err error
		if prices, err = cfg.BuildPriceTable(); err != nil {
			return nil, err
		}
	}
	return &Writer{Store: st, Cost: cs, Prices: prices, Config: cfg, Declared: declared, Log: log}, nil
}

func (w *Writer) init() {
	w.once.Do(func() {
		w.dirty = map[store.SessionRef]bool{}
	})
}

func (w *Writer) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// MarkDirty queues a session for the next drain.
func (w *Writer) MarkDirty(ref store.SessionRef) {
	w.init()
	w.mu.Lock()
	w.dirty[ref] = true
	w.mu.Unlock()
}

// Flush writes every queued session now.
func (w *Writer) Flush(ctx context.Context) error {
	w.init()
	w.mu.Lock()
	refs := make([]store.SessionRef, 0, len(w.dirty))
	for r := range w.dirty {
		refs = append(refs, r)
	}
	w.dirty = map[store.SessionRef]bool{}
	w.mu.Unlock()
	var errs []error
	for _, r := range refs {
		if _, err := w.WriteSession(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", r.Runtime, r.SessionID, err))
		}
	}
	return errors.Join(errs...)
}

// Run drains dirty sessions every Interval and settles energy windows
// every minute until ctx ends.
func (w *Writer) Run(ctx context.Context) {
	w.init()
	iv := w.Interval
	if iv <= 0 {
		iv = 2 * time.Second
	}
	tick := time.NewTicker(iv)
	defer tick.Stop()
	energy := time.NewTicker(time.Minute)
	defer energy.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = w.Flush(context.WithoutCancel(ctx))
			return
		case <-tick.C:
			if err := w.Flush(ctx); err != nil {
				w.Log.Warn("ledger flush", "err", err)
			}
		case <-energy.C:
			if err := w.SettleEnergy(ctx); err != nil {
				w.Log.Warn("ledger energy", "err", err)
			}
		}
	}
}

// Backfill writes every session with runs ending at or after since.
func (w *Writer) Backfill(ctx context.Context, since time.Time) error {
	refs, err := w.Cost.SessionRefs(ctx, since)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if _, err := w.WriteSession(ctx, r); err != nil {
			return fmt.Errorf("%s/%s: %w", r.Runtime, r.SessionID, err)
		}
	}
	return nil
}

// MarkAllDirty queues every session with runs ending at or after since,
// e.g. after an admin changes an account's kind or plan so its rows are
// re-evaluated (as corrections) on the next drain.
func (w *Writer) MarkAllDirty(ctx context.Context, since time.Time) error {
	refs, err := w.Cost.SessionRefs(ctx, since)
	if err != nil {
		return err
	}
	for _, r := range refs {
		w.MarkDirty(r)
	}
	return nil
}

// WriteSession prices every model call of one session and appends new
// rows and corrections. It returns the number of rows appended; rewriting
// an unchanged session appends nothing.
func (w *Writer) WriteSession(ctx context.Context, ref store.SessionRef) (int, error) {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	spans, events, ids, err := w.Store.SessionRecords(ctx, ref)
	if err != nil {
		return 0, err
	}
	spanRun, eventRun, err := w.Cost.SessionRunTags(ctx, ref)
	if err != nil {
		return 0, err
	}
	accts, err := loadAccounts(ctx, w.Store)
	if err != nil {
		return 0, err
	}
	calls := Calls(spans, events, ids, spanRun, eventRun)
	desired := make([]model.CostRecord, 0, len(calls))
	for _, c := range calls {
		desired = append(desired, w.callRow(c, accts))
	}
	existing, err := w.Cost.EffectiveLedger(ctx, store.LedgerFilter{Runtime: ref.Runtime, SessionID: ref.SessionID})
	if err != nil {
		return 0, err
	}
	return w.reconcile(ctx, desired, existing)
}

// reconcile appends desired rows that are new or differ from the effective
// row with the same ledger key (as a correction of it).
func (w *Writer) reconcile(ctx context.Context, desired, existing []model.CostRecord) (int, error) {
	cur := make(map[string]model.CostRecord, len(existing))
	for _, r := range existing {
		if r.LedgerKey != "" {
			cur[r.LedgerKey] = r
		}
	}
	var out []model.CostRecord
	for _, d := range desired {
		old, ok := cur[d.LedgerKey]
		switch {
		case !ok:
			d.ID = d.LedgerKey
		case sameRow(old, d):
			continue
		default:
			d.Corrects = old.ID
			d.ID = d.LedgerKey + "~" + shortHash(old.ID, rowDigest(d))
		}
		out = append(out, d)
	}
	return w.Cost.AppendLedger(ctx, out)
}

// callRow prices one model call.
func (w *Writer) callRow(c Call, accts accountSet) model.CostRecord {
	r := model.CostRecord{
		LedgerKey:   ledgerKey("call", c.Runtime, c.SessionID, c.Key),
		SubjectKind: "run", SubjectID: c.RunID,
		Runtime: c.Runtime, SessionID: c.SessionID, RunID: c.RunID, TurnID: c.TurnID,
		Model: c.Model, AgentName: c.AgentName,
		Quantity: float64(c.Usage.Total()), Unit: "tokens", Tokens: c.Usage,
		Start: c.Start, End: c.End, Confidence: 1,
		RuntimeEstimateUSD: c.EstimateUSD, HasEstimate: c.HasEstimate,
	}
	r.Tokens.CostUSD = 0
	if c.HasAIU {
		r.PlanUnits, r.PlanUnit = cost.CopilotCredits(c.NanoAIU), cost.UnitAICredits
	}

	acctID := c.AccountID
	if acctID == "" {
		acctID = w.matchDeclared(c)
	}
	acct, known := accts.get(acctID)
	if acctID != "" {
		r.BillingAccountID = accts.resolve(acctID)
	}

	// List value (API-equivalent) from the price table.
	price, ver, priced := w.lookup(c, acct)
	if priced {
		r.APIEquivUSD = price.CostWithCacheTTL(c.Usage, c.CacheWrite1hTokens)
	}

	if host, conf, ok := w.hostOf(c); ok {
		r.BillingModel, r.Host, r.Source, r.Confidence = model.BillingCompute, host.Name, "local:"+host.Name, conf
		if hid := w.hostAccount(host); hid != "" {
			r.BillingAccountID = accts.resolve(hid)
		}
		return r
	}
	switch {
	case known && (acct.Kind == model.BillingKindSubscriptionPlan || acct.Kind == model.BillingKindSeat):
		r.BillingModel = model.BillingSubscription
		r.Source = "plan:" + acct.Plan
		if priced {
			r.Source += ";list:" + ver
		}
	case acctID == "" && seatRuntimes[c.Runtime]:
		// Seat-billed runtimes (Copilot) are never metered per token, even
		// before a seat account is configured.
		r.BillingModel, r.Source = model.BillingSubscription, "seat:unconfigured"
		if priced {
			r.Source += ";list:" + ver
		}
	default:
		r.BillingModel = model.BillingMetered
		if priced {
			r.AmountUSD, r.Source = r.APIEquivUSD, "price-table:"+ver
		} else {
			r.Source, r.Confidence = "unpriced", 0
		}
	}
	if r.Quantity > 0 {
		r.Rate = r.AmountUSD / r.Quantity
	}
	return r
}

// seatRuntimes bill per seat or credit, never per token.
var seatRuntimes = map[string]bool{model.RuntimeCopilotCLI: true}

// lookup prices a call. An account price source "provider:<litellm
// provider>" prefers that provider's prices (bedrock, azure, vertex).
func (w *Writer) lookup(c Call, acct model.BillingAccount) (cost.Price, string, bool) {
	if w.Prices == nil || c.Model == "" {
		return cost.Price{}, "", false
	}
	at := c.Start
	if at.IsZero() {
		at = c.End
	}
	prov := ""
	if len(acct.PriceSource) > len("provider:") && acct.PriceSource[:len("provider:")] == "provider:" {
		prov = acct.PriceSource[len("provider:"):]
	}
	return w.Prices.LookupProvider(prov, c.Model, at)
}

func (w *Writer) matchDeclared(c Call) string {
	for _, d := range w.Declared {
		if m := d.Config.Match; m != nil && m.Matches(c.Runtime, c.Provider, c.Model) {
			return d.Account.ID
		}
	}
	return ""
}

// hostOf returns the local host that served a call: an endpoint match is
// explicit evidence (confidence 1), a model-name match is inferred (0.7,
// DESIGN.md §6.5).
func (w *Writer) hostOf(c Call) (cost.HostConfig, float64, bool) {
	if w.Config == nil {
		return cost.HostConfig{}, 0, false
	}
	for _, h := range w.Config.Hosts {
		if h.RunsModel("", c.Endpoint) {
			return h, 1, true
		}
	}
	for _, h := range w.Config.Hosts {
		if h.RunsModel(c.Model, "") {
			return h, 0.7, true
		}
	}
	return cost.HostConfig{}, 0, false
}

func (w *Writer) hostAccount(h cost.HostConfig) string {
	key := h.Account
	if key == "" {
		key = "host:" + h.Name
	}
	for _, d := range w.Declared {
		if d.Config.Key == key {
			return d.Account.ID
		}
	}
	return ""
}

func ledgerKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return "lk_" + hex.EncodeToString(h.Sum(nil)[:10])
}

func shortHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

func rowDigest(r model.CostRecord) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%.12g|%.12g|%.12g|%.12g|%.12g|%v|%d|%d|%d|%d|%s|%s|%d|%d",
		r.BillingModel, r.BillingAccountID, r.RunID, r.TurnID, r.Model, r.Host, r.Bucket, r.Source,
		r.AmountUSD, r.APIEquivUSD, r.RuntimeEstimateUSD, r.PlanUnits, r.KWh, r.HasEstimate,
		r.Tokens.InputTokens, r.Tokens.OutputTokens, r.Tokens.CacheReadTokens, r.Tokens.CacheWriteTokens,
		r.SubjectKind, r.SubjectID, r.Start.UnixNano(), r.End.UnixNano())
}

func feq(a, b float64) bool {
	return math.Abs(a-b) <= 1e-12+1e-9*math.Max(math.Abs(a), math.Abs(b))
}

// sameRow reports whether a stored row already says what d says.
func sameRow(old, d model.CostRecord) bool {
	return old.BillingModel == d.BillingModel && old.BillingAccountID == d.BillingAccountID &&
		old.RunID == d.RunID && old.TurnID == d.TurnID && old.Model == d.Model && old.Host == d.Host &&
		old.Bucket == d.Bucket && old.Source == d.Source && old.SubjectKind == d.SubjectKind && old.SubjectID == d.SubjectID &&
		old.HasEstimate == d.HasEstimate && old.PlanUnit == d.PlanUnit && old.Unit == d.Unit &&
		feq(old.AmountUSD, d.AmountUSD) && feq(old.APIEquivUSD, d.APIEquivUSD) &&
		feq(old.RuntimeEstimateUSD, d.RuntimeEstimateUSD) && feq(old.PlanUnits, d.PlanUnits) && feq(old.KWh, d.KWh) &&
		feq(old.Confidence, d.Confidence) &&
		old.Tokens.InputTokens == d.Tokens.InputTokens && old.Tokens.OutputTokens == d.Tokens.OutputTokens &&
		old.Tokens.CacheReadTokens == d.Tokens.CacheReadTokens && old.Tokens.CacheWriteTokens == d.Tokens.CacheWriteTokens &&
		old.Start.Equal(d.Start) && old.End.Equal(d.End)
}

// Hook wraps st so that every ReplaceGraph (one assembled session) marks
// the session dirty for w. The pipeline is unchanged: give it the wrapped
// store. Everything else passes through.
func Hook(st store.Store, w *Writer) store.Store { return &hooked{Store: st, w: w} }

type hooked struct {
	store.Store
	w *Writer
}

func (h *hooked) ReplaceGraph(ctx context.Context, ref store.SessionRef, g store.Graph) error {
	if err := h.Store.ReplaceGraph(ctx, ref, g); err != nil {
		return err
	}
	h.w.MarkDirty(ref)
	return nil
}

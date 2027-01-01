package api

// Cost engine endpoints (PLAN.md WS3):
//
//	GET   /api/v1/cost?group_by=agent,billing_model&from=&to=&billing_model=&account=
//	GET   /api/v1/cost/records?run_id=&runtime=&session_id=&host=&limit=
//	GET   /api/v1/cost/records/{key}/history
//	GET   /api/v1/billing-accounts
//	PATCH /api/v1/billing-accounts/{id}          {"label","kind","plan","price_source"}
//	POST  /api/v1/billing-accounts/{id}/merge    {"into": "<id>"}
//	GET   /api/v1/cost-centers
//	PUT   /api/v1/cost-centers                   {"kind","value","cost_center"} ("" deletes)
//	GET   /api/v1/plan-windows
//	POST  /api/v1/plan-windows                   (swarmwatch statusline)
//	GET   /api/v1/prices?model=
//
// Times are RFC 3339 or unix seconds. Billing accounts are shown by label
// or ba_ id only; identifier hashes are never serialised (ADR 0005).

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// CostAPI serves the cost endpoints. Store must implement store.Cost.
type CostAPI struct {
	Store  store.Store
	Config *cost.Config
	Prices *cost.PriceTable
	// Writer, when set, re-evaluates ledger rows after an account's kind
	// or plan changes.
	Writer *ledger.Writer
	Now    func() time.Time

	mu   sync.Mutex
	last map[string]store.PlanSample // dedupe of status-line posts
}

func (c *CostAPI) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *CostAPI) register(mux *http.ServeMux, s *Server) {
	cs, ok := c.Store.(store.Cost)
	if !ok {
		return
	}
	h := &costHandlers{CostAPI: c, cs: cs, s: s}
	mux.HandleFunc("GET /api/v1/cost", h.report)
	mux.HandleFunc("GET /api/v1/cost/records", h.records)
	mux.HandleFunc("GET /api/v1/cost/records/{key}/history", h.history)
	mux.HandleFunc("GET /api/v1/billing-accounts", h.accounts)
	mux.HandleFunc("PATCH /api/v1/billing-accounts/{id}", h.patchAccount)
	mux.HandleFunc("POST /api/v1/billing-accounts/{id}/merge", h.mergeAccount)
	mux.HandleFunc("GET /api/v1/cost-centers", h.costCenters)
	mux.HandleFunc("PUT /api/v1/cost-centers", h.putCostCenter)
	mux.HandleFunc("GET /api/v1/plan-windows", h.planWindows)
	mux.HandleFunc("POST /api/v1/plan-windows", h.postPlanWindows)
	mux.HandleFunc("GET /api/v1/prices", h.prices)
}

type costHandlers struct {
	*CostAPI
	cs store.Cost
	s  *Server
}

func parseTime(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Unix(n, 0).UTC(), nil
	}
	return time.Parse(time.RFC3339, v)
}

func (h *costHandlers) report(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err1 := parseTime(q.Get("from"))
	to, err2 := parseTime(q.Get("to"))
	if err := errors.Join(err1, err2); err != nil {
		writeErr(w, http.StatusBadRequest, "from/to: RFC 3339 or unix seconds")
		return
	}
	if to.IsZero() {
		to = h.now()
	}
	if from.IsZero() {
		from = to.Add(-30 * 24 * time.Hour)
	}
	from, to = from.UTC(), to.UTC()
	var groupBy []string
	for _, g := range strings.Split(q.Get("group_by"), ",") {
		if g = strings.TrimSpace(g); g != "" {
			groupBy = append(groupBy, g)
		}
	}
	rep, err := ledger.BuildReport(r.Context(), h.Store, h.cs, h.Config, ledger.Query{
		GroupBy: groupBy, From: from, To: to,
		BillingModel: model.BillingModel(q.Get("billing_model")), Account: q.Get("account"),
	})
	if err != nil {
		if strings.HasPrefix(err.Error(), "unknown group_by") {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		h.s.fail(w, err)
		return
	}
	writeJSON(w, rep)
}

func (h *costHandlers) records(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	from, err1 := parseTime(q.Get("from"))
	to, err2 := parseTime(q.Get("to"))
	if err := errors.Join(err1, err2); err != nil {
		writeErr(w, http.StatusBadRequest, "from/to: RFC 3339 or unix seconds")
		return
	}
	rows, err := h.cs.EffectiveLedger(r.Context(), store.LedgerFilter{
		RunID: q.Get("run_id"), Runtime: q.Get("runtime"), SessionID: q.Get("session_id"), Host: q.Get("host"),
		BillingModel: model.BillingModel(q.Get("billing_model")), From: from, To: to, Limit: limit,
	})
	if err != nil {
		h.s.fail(w, err)
		return
	}
	if rows == nil {
		rows = []model.CostRecord{}
	}
	writeJSON(w, map[string]any{"records": rows})
}

func (h *costHandlers) history(w http.ResponseWriter, r *http.Request) {
	rows, err := h.cs.LedgerHistory(r.Context(), r.PathValue("key"))
	if err != nil {
		h.s.fail(w, err)
		return
	}
	if len(rows) == 0 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, map[string]any{"records": rows})
}

// accountView is a billing account as the API shows it: label or ba_ id,
// identifier types only (never hashes).
type accountView struct {
	model.BillingAccount
	Display    string `json:"display"`
	CostCenter string `json:"cost_center,omitempty"`
}

func (h *costHandlers) accounts(w http.ResponseWriter, r *http.Request) {
	list, err := h.Store.BillingAccounts(r.Context())
	if err != nil {
		h.s.fail(w, err)
		return
	}
	rules, err := h.cs.CostCenterRules(r.Context())
	if err != nil {
		h.s.fail(w, err)
		return
	}
	cc := map[string]string{}
	for _, ru := range rules {
		if ru.Kind == store.CostCenterByAccount {
			cc[strings.ToLower(ru.Value)] = ru.CostCenter
		}
	}
	out := make([]accountView, 0, len(list))
	for _, a := range list {
		v := accountView{BillingAccount: a, Display: ledger.Display(a)}
		v.CostCenter = cc[strings.ToLower(a.ID)]
		if v.CostCenter == "" && a.Label != "" {
			v.CostCenter = cc[strings.ToLower(a.Label)]
		}
		out = append(out, v)
	}
	writeJSON(w, map[string]any{"accounts": out})
}

// mutationGuard rejects cross-site writes: the API has no auth on
// localhost, so a browser page elsewhere must not be able to post to it.
// Requiring a JSON content type forces a CORS preflight, which we never
// answer, and Sec-Fetch-Site/Origin catch the rest.
func mutationGuard(w http.ResponseWriter, r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
		writeErr(w, http.StatusForbidden, "cross-site request")
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		if !strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(o, "http://"), "https://"), r.Host) {
			writeErr(w, http.StatusForbidden, "cross-origin request")
			return false
		}
	}
	return true
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if !mutationGuard(w, r) {
		return false
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad JSON body")
		return false
	}
	return true
}

var validKinds = map[model.BillingAccountKind]bool{
	model.BillingKindUnknown: true, model.BillingKindMeteredAPI: true, model.BillingKindSubscriptionPlan: true,
	model.BillingKindSeat: true, model.BillingKindLocalCompute: true,
}

func (h *costHandlers) patchAccount(w http.ResponseWriter, r *http.Request) {
	var p store.BillingAccountPatch
	if !decodeBody(w, r, &p) {
		return
	}
	if p.Kind != nil && !validKinds[*p.Kind] {
		writeErr(w, http.StatusBadRequest, "unknown kind")
		return
	}
	if p.Plan != nil && *p.Plan != "" {
		if _, ok := h.Config.Plan(*p.Plan); !ok {
			writeErr(w, http.StatusBadRequest, "unknown plan (declare it in the cost config)")
			return
		}
	}
	if p.Label != nil && len(*p.Label) > maxField {
		writeErr(w, http.StatusBadRequest, "label too long")
		return
	}
	if p.PriceSource != nil && len(*p.PriceSource) > maxField {
		writeErr(w, http.StatusBadRequest, "price_source too long")
		return
	}
	if err := h.cs.UpdateBillingAccount(r.Context(), r.PathValue("id"), p); err != nil {
		h.s.fail(w, err)
		return
	}
	if (p.Kind != nil || p.Plan != nil || p.PriceSource != nil) && h.Writer != nil {
		if err := h.Writer.MarkAllDirty(r.Context(), h.now().Add(-62*24*time.Hour)); err != nil {
			h.s.fail(w, err)
			return
		}
	}
	h.accounts(w, r)
}

func (h *costHandlers) mergeAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Into string `json:"into"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Into == "" {
		writeErr(w, http.StatusBadRequest, "into required")
		return
	}
	if err := h.cs.MergeBillingAccount(r.Context(), r.PathValue("id"), body.Into); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.s.fail(w, err)
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.accounts(w, r)
}

func (h *costHandlers) costCenters(w http.ResponseWriter, r *http.Request) {
	rules, err := h.cs.CostCenterRules(r.Context())
	if err != nil {
		h.s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"rules": rules})
}

func (h *costHandlers) putCostCenter(w http.ResponseWriter, r *http.Request) {
	var rule store.CostCenterRule
	if !decodeBody(w, r, &rule) {
		return
	}
	if len(rule.Value) > maxField || len(rule.CostCenter) > maxField {
		writeErr(w, http.StatusBadRequest, "value or cost_center too long")
		return
	}
	if err := h.cs.SetCostCenterRule(r.Context(), rule); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.costCenters(w, r)
}

func (h *costHandlers) planWindows(w http.ResponseWriter, r *http.Request) {
	ws, err := ledger.PlanWindows(r.Context(), h.Store, h.cs, h.Config, h.now())
	if err != nil {
		h.s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"windows": ws})
}

// PlanWindowPost is what `swarmwatch statusline` sends: only the session
// id and rate-limit windows, never paths or other status-line fields.
type PlanWindowPost struct {
	Runtime   string `json:"runtime"`
	SessionID string `json:"session_id"`
	// Account optionally names the billing account (ba_ id or label);
	// otherwise it is resolved from the session's ledger rows.
	Account string             `json:"account,omitempty"`
	Windows []PlanWindowReport `json:"windows"`
}

// PlanWindowReport is one rate-limit window as Claude Code reports it:
// used_percentage 0–100, resets_at in unix epoch seconds.
type PlanWindowReport struct {
	Window         string  `json:"window"`
	UsedPercentage float64 `json:"used_percentage"`
	ResetsAt       int64   `json:"resets_at,omitempty"`
}

const planDedupe = 5 * time.Minute

// maxField bounds a stored string from a write endpoint.
const maxField = 200

// maxDedupe bounds the plan-window dedupe map; past it, entries older than
// planDedupe are dropped (they no longer suppress anything).
const maxDedupe = 10_000

func (h *costHandlers) postPlanWindows(w http.ResponseWriter, r *http.Request) {
	var p PlanWindowPost
	if !decodeBody(w, r, &p) {
		return
	}
	if p.Runtime == "" {
		p.Runtime = model.RuntimeClaudeCode
	}
	if len(p.Runtime) > 64 || len(p.SessionID) > maxField || len(p.Account) > maxField || len(p.Windows) > 16 {
		writeErr(w, http.StatusBadRequest, "payload too large")
		return
	}
	acct := ""
	if p.Account != "" {
		list, err := h.Store.BillingAccounts(r.Context())
		if err != nil {
			h.s.fail(w, err)
			return
		}
		for _, a := range list {
			if strings.EqualFold(a.ID, p.Account) || strings.EqualFold(a.Label, p.Account) {
				acct = a.ID
			}
		}
		if acct == "" {
			writeErr(w, http.StatusBadRequest, "unknown account")
			return
		}
	}
	now := h.now().UTC()
	var samples []store.PlanSample
	h.mu.Lock()
	if h.last == nil {
		h.last = map[string]store.PlanSample{}
	}
	if len(h.last) > maxDedupe {
		for k, v := range h.last {
			if now.Sub(v.Time) >= planDedupe {
				delete(h.last, k)
			}
		}
	}
	for _, win := range p.Windows {
		if win.Window == "" || len(win.Window) > 64 || win.UsedPercentage < 0 || win.UsedPercentage > 1000 {
			continue
		}
		s := store.PlanSample{
			Time: now, Source: "statusline", Runtime: p.Runtime, SessionID: p.SessionID, AccountID: acct,
			Window: win.Window, UsedRatio: win.UsedPercentage / 100,
		}
		if win.ResetsAt > 0 {
			s.ResetsAt = time.Unix(win.ResetsAt, 0).UTC()
		}
		k := p.Runtime + "\x00" + p.SessionID + "\x00" + acct + "\x00" + win.Window
		if prev, ok := h.last[k]; ok && prev.UsedRatio == s.UsedRatio && prev.ResetsAt.Equal(s.ResetsAt) && now.Sub(prev.Time) < planDedupe {
			continue
		}
		h.last[k] = s
		samples = append(samples, s)
	}
	h.mu.Unlock()
	if err := h.cs.AppendPlanSamples(r.Context(), samples); err != nil {
		h.s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"recorded": len(samples)})
}

func (h *costHandlers) prices(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"seed": cost.Seed()}
	if h.Prices != nil {
		out["versions"] = h.Prices.Versions()
		if m := r.URL.Query().Get("model"); m != "" {
			at, err := parseTime(r.URL.Query().Get("at"))
			if err != nil {
				writeErr(w, http.StatusBadRequest, "at: RFC 3339 or unix seconds")
				return
			}
			if at.IsZero() {
				at = h.now()
			}
			p, ver, ok := h.Prices.Lookup(m, at)
			out["lookup"] = map[string]any{"model": m, "found": ok, "version": ver, "price": p}
		}
	}
	writeJSON(w, out)
}

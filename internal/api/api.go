// Package api serves swarmwatch's JSON API and the embedded web UI.
//
// Routes (all GET, JSON):
//
//	/api/v1/healthz                  liveness
//	/api/v1/readyz                   readiness (503 while starting or draining)
//	/api/v1/runs?roots=1&runtime=&host=&tests=0&limit=   run list (roots carry subtree roll-ups,
//	                                 a health strip of run statuses, the subagent names and the
//	                                 hosts below them); host= keeps trees with a run on that
//	                                 machine, tests=0 hides synthetic install-check runs
//	/api/v1/runs/{id}                one run
//	/api/v1/runs/{id}/tree           the whole run tree containing {id}
//	/api/v1/runs/{id}/spans          spans owned by run {id}
//	/api/v1/runs/{id}/ledger         cost ledger rows for run {id}
//	/api/v1/runs/{id}/inference      gateway calls sharing a trace with run {id} (ui_calls.go)
//	/api/v1/turns, /runs/{id}/turns, /runs/{id}/graph, /stalls   run graph (rungraph.go)
//	/api/v1/alerts?resolved=1        active alerts (alerts.go)
//	/api/v1/alerts/history?limit=    alert state transitions (alerts.go)
//	/api/v1/calibration              calibration cells, live and offline apart (calibration.go)
//	/api/v1/claims                   claims, verdicts and claim accuracy (calibration.go)
//	/api/v1/inspection, /agents, /inference, /hosts   UI read models (ui_*.go)
//	/api/v1/colony/...               bee-inspired colony views (colony.go)
//	/api/v1/auth/whoami, /auth/*     identity and login (internal/auth, ADR 0007)
//	/metrics                         Prometheus exposition (Server.Metrics)
//
// The API is versioned under /api/v1; additive changes only within a version.
package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Server is the HTTP API + UI.
type Server struct {
	Store   store.Store
	UI      fs.FS // built UI assets (index.html at the root); may be nil
	Version string
	Log     *slog.Logger
	// Cost serves the cost-engine endpoints (cost.go); nil disables them.
	Cost *CostAPI
	// Colony serves the colony endpoints (colony.go); nil disables them.
	Colony *ColonyAPI
	// WriteToken, when set, is the bearer token every non-GET request
	// needs. RequireWriteToken refuses writes outright while no token is
	// set: serve sets it for a non-loopback listener, where other hosts or
	// pods can reach the API.
	WriteToken        string
	RequireWriteToken bool
	// Auth, when set, authenticates every request and enforces roles
	// (ADR 0007); in auth mode none it only audits writes and guards
	// /metrics with the metrics token.
	Auth *auth.Authenticator
	// Metrics serves GET /metrics behind the same authentication.
	Metrics http.Handler
	// Ready reports readiness for /api/v1/readyz; nil means always ready.
	Ready func() bool
	// Setup is served at GET /api/v1/setup for the first-run panel and the
	// demo ribbon (setup.go); nil serves an empty one.
	Setup *Setup
	// Endpoints are the configured scrape targets (names, machines and
	// aliases) for the Hosts page and the inference calls view.
	Endpoints []EndpointInfo
	// Hosts is the host attribution config (serve -hosts-config): aliases
	// fold a machine's names into one row on the Hosts page, and a host
	// filter matches every name of the machine. Display only; nil is none.
	Hosts *hostattr.Config
	// ClearDemo, set only for a demo database, serves POST
	// /api/v1/demo/clear: it stops the server, which then deletes the demo.
	ClearDemo func()
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/healthz", s.healthz)
	mux.HandleFunc("GET /api/v1/readyz", s.readyz)
	mux.HandleFunc("GET /api/v1/runs", s.listRuns)
	mux.HandleFunc("GET /api/v1/runs/{id}", s.getRun)
	mux.HandleFunc("GET /api/v1/runs/{id}/tree", s.tree)
	mux.HandleFunc("GET /api/v1/runs/{id}/spans", s.spans)
	mux.HandleFunc("GET /api/v1/runs/{id}/ledger", s.ledger)
	s.registerRunGraph(mux) // turns, graph, stalls (rungraph.go)
	if s.Cost != nil {
		s.Cost.register(mux, s)
	}
	mux.HandleFunc("GET /api/v1/alerts", s.alerts)
	mux.HandleFunc("GET /api/v1/alerts/history", s.alertHistory)
	mux.HandleFunc("GET /api/v1/calibration", s.calibration)
	mux.HandleFunc("GET /api/v1/claims", s.claimsList)
	s.registerUI(mux)         // inspection, agents, inference, hosts (ui_*.go)
	s.registerSetup(mux)      // first-run panel and demo ribbon (setup.go)
	s.Colony.register(mux, s) // colony views (colony.go)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusNotFound, "no such endpoint")
	})
	mux.Handle("/", s.uiHandler())
	if s.Metrics != nil {
		mux.Handle("GET /metrics", s.Metrics)
	}
	h := s.writeAuth(mux)
	if s.Auth != nil {
		h = s.Auth.Wrap(h)
	}
	return securityHeaders(http.NewCrossOriginProtection().Handler(h))
}

// identityMode reports whether an auth mode other than none is on.
func (s *Server) identityMode() bool { return s.Auth != nil && s.Auth.Mode() != auth.ModeNone }

// writeAuth guards the state-changing methods with WriteToken in auth mode
// none; the other modes authorize writes by role.
func (s *Server) writeAuth(h http.Handler) http.Handler {
	if s.identityMode() {
		return h
	}
	bad := auth.NewFailureLimiter() // wrong -api-token guesses, per client
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			h.ServeHTTP(w, r)
			return
		}
		if s.WriteToken == "" {
			if s.RequireWriteToken {
				writeErr(w, http.StatusForbidden, "writes are disabled on a non-loopback listener without -api-token")
				return
			}
			h.ServeHTTP(w, r)
			return
		}
		if blocked, wait := bad.Blocked(r.RemoteAddr); blocked {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
			writeErr(w, http.StatusTooManyRequests, "too many failed credentials; retry later")
			return
		}
		got := r.Header.Get("Authorization")
		if subtle.ConstantTimeCompare([]byte(got), []byte("Bearer "+s.WriteToken)) != 1 {
			bad.Fail(r.RemoteAddr)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// contentSecurityPolicy allows only same-origin script and connections.
// Inline style attributes are allowed (React style props); inline script
// is not.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// securityHeaders sets defensive headers; the caller wraps the mux in
// http.CrossOriginProtection so a cross-site page cannot drive the write
// endpoints (CSRF).
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if s.Log != nil {
		s.Log.Error("api error", "err", err)
	}
	writeErr(w, http.StatusInternalServerError, "internal error")
}

// healthz is open to probes; behind authentication the version is shown
// only to signed-in callers.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	if s.identityMode() && auth.FromContext(r.Context()) == nil {
		writeJSON(w, map[string]string{"status": "ok"})
		return
	}
	writeJSON(w, map[string]string{"status": "ok", "version": s.Version})
}

func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	if s.Ready != nil && !s.Ready() {
		writeErr(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	writeJSON(w, map[string]string{"status": "ready"})
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	runs, err := s.Store.ListRuns(r.Context(), store.RunFilter{
		RootsOnly: q.Get("roots") == "1" || q.Get("roots") == "true",
		Runtime:   q.Get("runtime"),
		Host:      q.Get("host"),
		HostNames: s.hostNames(q.Get("host")),
		HideTests: q.Get("tests") == "0" || q.Get("tests") == "false",
		Limit:     limit,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"runs": runs})
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.Store.GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, run)
}

func (s *Server) tree(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.Tree(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, t)
}

func (s *Server) spans(w http.ResponseWriter, r *http.Request) {
	sp, err := s.Store.RunSpans(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if sp == nil {
		writeJSON(w, map[string]any{"spans": []any{}})
		return
	}
	writeJSON(w, map[string]any{"spans": sp})
}

func (s *Server) ledger(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.Ledger(r.Context(), "run", r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if rows == nil {
		writeJSON(w, map[string]any{"records": []any{}})
		return
	}
	writeJSON(w, map[string]any{"records": rows})
}

const noUI = `<!doctype html><meta charset="utf-8"><title>swarmwatch</title>
<body style="font-family:system-ui;margin:2rem"><h1>swarmwatch</h1>
<p>The web UI is not built into this binary. Run <code>make ui build</code>.
The JSON API is at <a href="/api/v1/runs?roots=1">/api/v1/runs</a>.</p></body>`

// uiHandler serves the single-page app: real files as-is, every other path
// falls back to index.html so client-side routes work on reload.
func (s *Server) uiHandler() http.Handler {
	if s.UI == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(noUI))
		})
	}
	if _, err := fs.Stat(s.UI, "index.html"); err != nil {
		s.UI = nil
		return s.uiHandler()
	}
	files := http.FileServerFS(s.UI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path[1:]
		if p != "" {
			if _, err := fs.Stat(s.UI, p); err == nil {
				files.ServeHTTP(w, r)
				return
			}
		}
		http.ServeFileFS(w, r, s.UI, "index.html")
	})
}

// hostNames are the other names of a host filter's machine (configured
// aliases), so runs stored under any of them match.
func (s *Server) hostNames(host string) []string {
	if host == "" || s.Hosts == nil {
		return nil
	}
	return s.Hosts.Names(host)
}

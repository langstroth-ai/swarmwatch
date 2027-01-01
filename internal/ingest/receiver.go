// Package ingest receives OTLP over gRPC (:4317) and HTTP (:4318) and hands
// each request, as collector pdata, to a Sink.
//
// We deliberately do not embed the full OpenTelemetry Collector; see
// docs/adr/0001-otlp-ingest-without-full-collector.md. The receiver speaks
// standard OTLP (protobuf and JSON over HTTP, protobuf over gRPC, optional
// gzip) and uses the collector's pdata types, so swarmwatch processors can
// later be wrapped as collector components without rewriting them.
package ingest

import (
	"compress/gzip"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	_ "google.golang.org/grpc/encoding/gzip" // OTLP exporters gzip gRPC by default; MaxRecvMsgSize bounds the inflated size
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/langstroth-ai/swarmwatch/internal/auth"
)

// Sink consumes decoded OTLP payloads. Implementations must be safe for
// concurrent use; the receiver calls them from many goroutines.
type Sink interface {
	ConsumeTraces(ctx context.Context, td ptrace.Traces) error
	ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error
	ConsumeLogs(ctx context.Context, ld plog.Logs) error
}

// Config configures the receiver. Empty addresses disable that protocol.
type Config struct {
	GRPCAddr string // e.g. "127.0.0.1:4317"
	HTTPAddr string // e.g. "127.0.0.1:4318"
	// Token, when set, is required as "Authorization: Bearer <token>".
	Token string
	// Tokens are per-source ingest tokens (source name -> token). A request
	// is accepted when its bearer token matches Token or any of these; the
	// matching source is logged at debug level. Giving each sender its own
	// token lets one be revoked without rotating the others.
	Tokens map[string]string
	// MaxBodyBytes bounds a single request (HTTP body after decompression,
	// gRPC message). The per-signal limits override it when set.
	MaxBodyBytes                               int64
	MaxTraceBytes, MaxMetricBytes, MaxLogBytes int64
	// MaxInFlight bounds concurrent export requests. Beyond it the receiver
	// pushes back (HTTP 503 + Retry-After, gRPC UNAVAILABLE + RetryInfo) so
	// OTLP exporters retry later instead of piling up (default 64).
	MaxInFlight int
	// ReadTimeout bounds reading one HTTP request, body included, so a
	// client trickling its body cannot hold an in-flight slot (default 30s).
	ReadTimeout time.Duration
	// Admit, when set, is asked before each export request is read; an
	// error refuses it retryably (HTTP 503 + Retry-After, gRPC UNAVAILABLE
	// + RetryInfo), e.g. while the data volume is nearly full.
	Admit func() error
	// RetryAfter is the delay advertised on back-pressure (default 1s).
	RetryAfter time.Duration
	// TLSCertFile and TLSKeyFile turn on TLS for both protocols.
	TLSCertFile, TLSKeyFile string
	// AllowInsecure permits plaintext on a non-loopback address. Without
	// it, Start refuses to expose plaintext OTLP beyond localhost
	// (DESIGN.md §11: TLS on OTLP when not on localhost).
	AllowInsecure bool
	// AllowNoToken permits a non-loopback listener without Token. Without
	// it, Start refuses: anyone who can reach the port could forge usage,
	// cost and host liveness.
	AllowNoToken bool
	// Resource, when set, is called on every resource of an accepted
	// request before the sink sees it, with the name of the per-source
	// token that authenticated it ("" for the shared token or none). serve
	// uses it for host attribution (internal/hostattr), which is display
	// only.
	Resource func(source string, attrs pcommon.Map)
	// AllowedHosts are Host names (host or host:port) the OTLP/HTTP
	// listener answers on besides loopback names, when it is bound to
	// loopback and no ingest token is required (a reverse proxy such as
	// tailscale serve in front forwards its own name). Every other name is
	// refused, so a DNS-rebinding page cannot post telemetry.
	AllowedHosts []string
}

// Defaults.
const (
	DefaultMaxBody     = 32 << 20
	DefaultMaxInFlight = 64
	DefaultRetryAfter  = time.Second
	DefaultReadTimeout = 30 * time.Second
)

// ErrInsecure is returned by Start for a plaintext non-loopback listener
// without Config.AllowInsecure.
var ErrInsecure = errors.New("refusing plaintext OTLP on a non-loopback address: set a TLS certificate or allow insecure explicitly")

// ErrNoToken is returned by Start for a non-loopback listener without a
// token and without Config.AllowNoToken.
var ErrNoToken = errors.New("refusing unauthenticated OTLP on a non-loopback address: set an ingest token or allow no token explicitly")

// Receiver is a running OTLP receiver.
type Receiver struct {
	cfg   Config
	sink  Sink
	log   *slog.Logger
	grpc  *grpc.Server
	http  *http.Server
	addrs []string
	slots chan struct{} // in-flight export requests
	stats counters
	// badAuth slows down guessing ingest tokens (per client address).
	badAuth *auth.FailureLimiter
	// wrapListener lets tests observe the gRPC listener.
	wrapListener func(net.Listener) net.Listener
	// auth is the token set in force; SetTokens swaps it atomically, so a
	// revoked or added token applies to the next request without a
	// restart.
	auth atomic.Pointer[authSet]
}

// authSet is one immutable generation of ingest tokens.
type authSet struct {
	token  string
	tokens map[string]string
}

func (a *authSet) required() bool {
	if a.token != "" {
		return true
	}
	for _, t := range a.tokens {
		if t != "" {
			return true
		}
	}
	return false
}

// ErrNoTokens is returned by SetTokens for a set without any token:
// a reload must never switch authentication off.
var ErrNoTokens = errors.New("refusing a token reload without any token: authentication would be switched off")

// SetTokens replaces the shared and per-source ingest tokens on a running
// receiver. A set without any non-empty token is refused (ErrNoTokens) and
// the previous set stays in force.
func (r *Receiver) SetTokens(token string, tokens map[string]string) error {
	cp := make(map[string]string, len(tokens))
	for k, v := range tokens {
		cp[k] = v
	}
	a := &authSet{token: token, tokens: cp}
	if !a.required() {
		return ErrNoTokens
	}
	r.auth.Store(a)
	return nil
}

// Sources returns the names of the per-source tokens in force, sorted.
func (r *Receiver) Sources() []string {
	a := r.auth.Load()
	out := make([]string, 0, len(a.tokens))
	for k, v := range a.tokens {
		if v != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// New returns an unstarted receiver.
func New(cfg Config, sink Sink, log *slog.Logger) *Receiver {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultMaxBody
	}
	for _, l := range []*int64{&cfg.MaxTraceBytes, &cfg.MaxMetricBytes, &cfg.MaxLogBytes} {
		if *l <= 0 {
			*l = cfg.MaxBodyBytes
		}
	}
	if cfg.MaxInFlight <= 0 {
		cfg.MaxInFlight = DefaultMaxInFlight
	}
	if cfg.RetryAfter <= 0 {
		cfg.RetryAfter = DefaultRetryAfter
	}
	if cfg.ReadTimeout <= 0 {
		cfg.ReadTimeout = DefaultReadTimeout
	}
	if log == nil {
		log = slog.Default()
	}
	r := &Receiver{cfg: cfg, sink: sink, log: log, slots: make(chan struct{}, cfg.MaxInFlight), badAuth: auth.NewFailureLimiter()}
	tokens := make(map[string]string, len(cfg.Tokens))
	for k, v := range cfg.Tokens {
		tokens[k] = v
	}
	r.auth.Store(&authSet{token: cfg.Token, tokens: tokens})
	return r
}

// limit returns the body limit of a signal.
func (r *Receiver) limit(sig signal) int64 {
	switch sig {
	case signalTraces:
		return r.cfg.MaxTraceBytes
	case signalMetrics:
		return r.cfg.MaxMetricBytes
	}
	return r.cfg.MaxLogBytes
}

// acquire takes an in-flight slot without waiting; false means push back.
func (r *Receiver) acquire() bool {
	select {
	case r.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (r *Receiver) release() { <-r.slots }

// tlsConfig loads the certificate, or returns nil without TLS. A plaintext
// non-loopback address is refused unless AllowInsecure, and a non-loopback
// address without a token unless AllowNoToken.
func (r *Receiver) tlsConfig(addrs ...string) (*tls.Config, error) {
	cfg, err := r.tlsOrPlain(addrs...)
	if err != nil {
		return nil, err
	}
	if !r.authRequired() && !r.cfg.AllowNoToken {
		for _, a := range addrs {
			if a != "" && !IsLoopback(a) {
				return nil, fmt.Errorf("%s: %w", a, ErrNoToken)
			}
		}
	}
	return cfg, nil
}

func (r *Receiver) tlsOrPlain(addrs ...string) (*tls.Config, error) {
	if r.cfg.TLSCertFile != "" || r.cfg.TLSKeyFile != "" {
		cert, err := tls.LoadX509KeyPair(r.cfg.TLSCertFile, r.cfg.TLSKeyFile)
		if err != nil {
			return nil, fmt.Errorf("otlp tls: %w", err)
		}
		return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
	}
	if !r.cfg.AllowInsecure {
		for _, a := range addrs {
			if a != "" && !IsLoopback(a) {
				return nil, fmt.Errorf("%s: %w", a, ErrInsecure)
			}
		}
	}
	return nil, nil
}

// IsLoopback reports whether a listen address binds only the loopback
// interface ("127.0.0.1:4317", "[::1]:4317", "localhost:4317").
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Handler returns the OTLP/HTTP handler (POST /v1/{traces,metrics,logs}).
// It is exported so the API server can mount it on its own listener too.
func (r *Receiver) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/traces", r.handle(signalTraces))
	mux.HandleFunc("POST /v1/metrics", r.handle(signalMetrics))
	mux.HandleFunc("POST /v1/logs", r.handle(signalLogs))
	return mux
}

// Start binds the listeners and serves in the background. It returns once
// the sockets are bound, so callers can rely on the ports being open.
func (r *Receiver) Start() error {
	tlsCfg, err := r.tlsConfig(r.cfg.GRPCAddr, r.cfg.HTTPAddr)
	if err != nil {
		return err
	}
	if r.cfg.GRPCAddr != "" {
		ln, err := net.Listen("tcp", r.cfg.GRPCAddr)
		if err != nil {
			return fmt.Errorf("otlp grpc listen: %w", err)
		}
		maxMsg := max(r.cfg.MaxTraceBytes, r.cfg.MaxMetricBytes, r.cfg.MaxLogBytes)
		opts := []grpc.ServerOption{
			grpc.InTapHandle(r.authTap), // reject (and take a slot) before the message is read
			grpc.StatsHandler(slotRelease{}),
			grpc.UnaryInterceptor(r.authInterceptor), grpc.MaxRecvMsgSize(int(maxMsg)),
			grpc.MaxConcurrentStreams(uint32(r.cfg.MaxInFlight)),
			grpc.ConnectionTimeout(r.cfg.ReadTimeout),
		}
		if tlsCfg != nil {
			opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
		}
		r.grpc = grpc.NewServer(opts...)
		ptraceotlp.RegisterGRPCServer(r.grpc, &traceServer{r: r})
		pmetricotlp.RegisterGRPCServer(r.grpc, &metricServer{r: r})
		plogotlp.RegisterGRPCServer(r.grpc, &logServer{r: r})
		r.addrs = append(r.addrs, "grpc://"+ln.Addr().String())
		if r.wrapListener != nil {
			ln = r.wrapListener(ln)
		}
		go func() {
			if err := r.grpc.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				r.log.Error("otlp grpc server stopped", "err", err)
			}
		}()
	}
	if r.cfg.HTTPAddr != "" {
		ln, err := net.Listen("tcp", r.cfg.HTTPAddr)
		if err != nil {
			r.Shutdown(context.Background())
			return fmt.Errorf("otlp http listen: %w", err)
		}
		h := r.Handler()
		if IsLoopback(r.cfg.HTTPAddr) {
			// DNS rebinding: unauthenticated loopback ingest answers only
			// on loopback names and the allowed ones.
			known := auth.LoopbackOrAllowed(r.cfg.AllowedHosts)
			h = auth.RequireHost(h, func(host string) bool { return r.authRequired() || known(host) },
				"host not allowed on a loopback OTLP listener")
		}
		r.http = &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout: r.cfg.ReadTimeout, IdleTimeout: 2 * time.Minute}
		scheme := "http://"
		if tlsCfg != nil {
			ln = tls.NewListener(ln, tlsCfg)
			scheme = "https://"
		}
		r.addrs = append(r.addrs, scheme+ln.Addr().String())
		go func() {
			if err := r.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				r.log.Error("otlp http server stopped", "err", err)
			}
		}()
	}
	return nil
}

// Addrs returns the bound listener addresses (useful with ":0" in tests).
func (r *Receiver) Addrs() []string { return r.addrs }

// Shutdown stops accepting on both protocols and waits for in-flight
// requests to finish until ctx ends; then it closes what is left (a sender
// cut off this way retries: it never got a success).
func (r *Receiver) Shutdown(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if r.http != nil {
			if err := r.http.Shutdown(ctx); err != nil {
				_ = r.http.Close()
			}
		}
	}()
	if r.grpc != nil {
		stopped := make(chan struct{})
		go func() { r.grpc.GracefulStop(); close(stopped) }()
		select {
		case <-stopped:
		case <-ctx.Done():
			r.grpc.Stop()
		}
	}
	<-done
}

type signal int

const (
	signalTraces signal = iota
	signalMetrics
	signalLogs
)

// authRequired reports whether any ingest token is configured.
func (r *Receiver) authRequired() bool { return r.auth.Load().required() }

func (r *Receiver) authorized(header string) bool {
	ok, _ := r.authorize(header)
	return ok
}

// authorize checks a bearer header and returns the name of the per-source
// token that matched ("" for the shared token, or when no token is
// required).
func (r *Receiver) authorize(header string) (bool, string) {
	a := r.auth.Load() // one generation for the whole check
	if !a.required() {
		return true, ""
	}
	// Compare against every token (no early exit), so timing does not
	// reveal which source matched or how many there are.
	ok := 0
	matched := ""
	if a.token != "" {
		ok |= subtle.ConstantTimeCompare([]byte(header), []byte("Bearer "+a.token))
	}
	for src, t := range a.tokens {
		if t == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(header), []byte("Bearer "+t)) == 1 {
			ok, matched = 1, src
		}
	}
	if ok == 1 && matched != "" && r.log != nil {
		r.log.Debug("otlp ingest", "source", matched)
	}
	if ok != 1 {
		return false, ""
	}
	return true, matched
}

// sourceKey carries the authenticating token's source name in a request
// context.
type sourceKey struct{}

func withSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, sourceKey{}, source)
}

func sourceOf(ctx context.Context) string {
	s, _ := ctx.Value(sourceKey{}).(string)
	return s
}

// AttrIngestSource is stamped on every resource of a request that a
// per-source ingest token authenticated: the token's source name. A
// sender's own value is always removed, so the attribute says which token
// sent a record, never what the sender claims (host heartbeats are bound
// to it).
const AttrIngestSource = "swarmwatch.ingest.source"

// stamp records the authenticating source on each resource of a payload
// and runs Config.Resource on it.
func (r *Receiver) stamp(ctx context.Context, attrs func(func(pcommon.Map))) {
	src := sourceOf(ctx)
	attrs(func(m pcommon.Map) {
		m.Remove(AttrIngestSource)
		if src != "" {
			m.PutStr(AttrIngestSource, src)
		}
		if r.cfg.Resource != nil {
			r.cfg.Resource(src, m)
		}
	})
}

func (r *Receiver) consumeLogs(ctx context.Context, ld plog.Logs) error {
	r.stamp(ctx, func(f func(pcommon.Map)) {
		for i := 0; i < ld.ResourceLogs().Len(); i++ {
			f(ld.ResourceLogs().At(i).Resource().Attributes())
		}
	})
	return r.sink.ConsumeLogs(ctx, ld)
}

func (r *Receiver) handle(sig signal) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if blocked, wait := r.badAuth.Blocked(req.RemoteAddr); blocked && r.authRequired() {
			r.stats.reject(sig, ReasonUnauthorized)
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
			http.Error(w, "too many failed ingest tokens; retry later", http.StatusTooManyRequests)
			return
		}
		ok, source := r.authorize(req.Header.Get("Authorization"))
		if !ok {
			r.badAuth.Fail(req.RemoteAddr)
			r.stats.reject(sig, ReasonUnauthorized)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		isJSON, ok := otlpMediaType(req.Header.Get("Content-Type"))
		if !ok {
			r.stats.reject(sig, ReasonInvalid)
			http.Error(w, "unsupported Content-Type: use application/x-protobuf or application/json", http.StatusUnsupportedMediaType)
			return
		}
		if err := r.admit(); err != nil {
			r.stats.reject(sig, ReasonDiskLow)
			r.pushBack(w, err.Error())
			return
		}
		if !r.acquire() {
			r.stats.reject(sig, ReasonOverloaded)
			r.pushBack(w, "too many concurrent export requests")
			return
		}
		defer r.release()
		body, err := readBody(req, r.limit(sig))
		if err != nil {
			code, reason := http.StatusBadRequest, ReasonInvalid
			if errors.Is(err, errTooLarge) {
				code, reason = http.StatusRequestEntityTooLarge, ReasonTooLarge
			}
			r.stats.reject(sig, reason)
			http.Error(w, err.Error(), code)
			return
		}
		resp, err := r.decodeAndConsume(withSource(req.Context(), source), sig, body, isJSON)
		var de decodeError
		switch {
		case errors.As(err, &de):
			r.stats.reject(sig, ReasonInvalid)
			r.log.Warn("otlp http request rejected", "err", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		case err != nil:
			// The payload was fine; storing it failed (e.g. the database
			// is busy). Retryable: the exporter keeps the data.
			r.stats.reject(sig, ReasonStoreError)
			r.log.Warn("otlp http request not stored", "err", err)
			r.pushBack(w, "temporarily unable to store telemetry")
			return
		}
		r.stats.accepted[sig].Add(1)
		if isJSON {
			w.Header().Set("Content-Type", "application/json")
		} else {
			w.Header().Set("Content-Type", "application/x-protobuf")
		}
		_, _ = w.Write(resp)
	}
}

func (r *Receiver) admit() error {
	if r.cfg.Admit == nil {
		return nil
	}
	return r.cfg.Admit()
}

// pushBack answers with 503 and Retry-After, which OTLP exporters treat as
// retryable.
func (r *Receiver) pushBack(w http.ResponseWriter, msg string) {
	w.Header().Set("Retry-After", strconv.Itoa(int(max(1, r.cfg.RetryAfter.Round(time.Second)/time.Second))))
	http.Error(w, msg, http.StatusServiceUnavailable)
}

// otlpMediaType accepts only the OTLP/HTTP media types and reports whether
// the body is JSON. Anything else, a missing type included, is refused: a
// web page can send text/plain or form bodies to a loopback port without a
// CORS preflight, while these types always need one, which the receiver
// never grants. Real OTLP exporters always set one of them.
func otlpMediaType(ct string) (isJSON, ok bool) {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false, false
	}
	switch mt {
	case "application/json":
		return true, true
	case "application/x-protobuf", "application/protobuf":
		return false, true
	}
	return false, false
}

var errTooLarge = errors.New("request too large")

// decodeError marks a malformed payload (not retryable).
type decodeError struct{ err error }

func (e decodeError) Error() string { return "decode: " + e.err.Error() }
func (e decodeError) Unwrap() error { return e.err }

func readBody(req *http.Request, limit int64) ([]byte, error) {
	var rd io.Reader = req.Body
	if strings.EqualFold(req.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(req.Body)
		if err != nil {
			return nil, errors.New("malformed gzip body")
		}
		defer gz.Close()
		rd = gz
	}
	b, err := io.ReadAll(io.LimitReader(rd, limit+1))
	if err != nil {
		return nil, errors.New("could not read the request body")
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: body exceeds %d bytes", errTooLarge, limit)
	}
	return b, nil
}

func (r *Receiver) decodeAndConsume(ctx context.Context, sig signal, body []byte, isJSON bool) ([]byte, error) {
	switch sig {
	case signalTraces:
		in := ptraceotlp.NewExportRequest()
		if err := unmarshal(in, body, isJSON); err != nil {
			return nil, decodeError{err}
		}
		if err := checkTraces(in.Traces()); err != nil {
			return nil, decodeError{err}
		}
		resp, err := r.consumeTraces(ctx, in.Traces())
		if err != nil {
			return nil, err
		}
		return marshal(resp, isJSON)
	case signalMetrics:
		in := pmetricotlp.NewExportRequest()
		if err := unmarshal(in, body, isJSON); err != nil {
			return nil, decodeError{err}
		}
		if err := checkMetrics(in.Metrics()); err != nil {
			return nil, decodeError{err}
		}
		resp, err := r.consumeMetrics(ctx, in.Metrics())
		if err != nil {
			return nil, err
		}
		return marshal(resp, isJSON)
	default:
		in := plogotlp.NewExportRequest()
		if err := unmarshal(in, body, isJSON); err != nil {
			return nil, decodeError{err}
		}
		if err := checkLogs(in.Logs()); err != nil {
			return nil, decodeError{err}
		}
		if err := r.consumeLogs(ctx, in.Logs()); err != nil {
			return nil, err
		}
		return marshal(plogotlp.NewExportResponse(), isJSON)
	}
}

// consumeTraces drops spans that can't be stored (missing trace or span
// id), hands the rest to the sink and reports the drops as an OTLP partial
// success.
func (r *Receiver) consumeTraces(ctx context.Context, td ptrace.Traces) (ptraceotlp.ExportResponse, error) {
	resp := ptraceotlp.NewExportResponse()
	if n := dropInvalidSpans(td); n > 0 {
		resp.PartialSuccess().SetRejectedSpans(n)
		resp.PartialSuccess().SetErrorMessage(fmt.Sprintf("%d spans without a valid trace or span id were rejected", n))
	}
	if td.SpanCount() == 0 {
		return resp, nil
	}
	r.stamp(ctx, func(f func(pcommon.Map)) {
		for i := 0; i < td.ResourceSpans().Len(); i++ {
			f(td.ResourceSpans().At(i).Resource().Attributes())
		}
	})
	return resp, r.sink.ConsumeTraces(ctx, td)
}

// consumeMetrics reports data points of types swarmwatch does not store
// (exponential histograms, summaries) as a partial success.
func (r *Receiver) consumeMetrics(ctx context.Context, md pmetric.Metrics) (pmetricotlp.ExportResponse, error) {
	resp := pmetricotlp.NewExportResponse()
	if n := unsupportedPoints(md); n > 0 {
		resp.PartialSuccess().SetRejectedDataPoints(n)
		resp.PartialSuccess().SetErrorMessage(fmt.Sprintf("%d exponential-histogram or summary data points are not stored", n))
	}
	r.stamp(ctx, func(f func(pcommon.Map)) {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			f(md.ResourceMetrics().At(i).Resource().Attributes())
		}
	})
	return resp, r.sink.ConsumeMetrics(ctx, md)
}

func dropInvalidSpans(td ptrace.Traces) int64 {
	var n int64
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		sss := rss.At(i).ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			sss.At(j).Spans().RemoveIf(func(sp ptrace.Span) bool {
				bad := sp.TraceID().IsEmpty() || sp.SpanID().IsEmpty()
				if bad {
					n++
				}
				return bad
			})
		}
	}
	return n
}

func unsupportedPoints(md pmetric.Metrics) int64 {
	var n int64
	rms := md.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				switch m := ms.At(k); m.Type() {
				case pmetric.MetricTypeExponentialHistogram:
					n += int64(m.ExponentialHistogram().DataPoints().Len())
				case pmetric.MetricTypeSummary:
					n += int64(m.Summary().DataPoints().Len())
				}
			}
		}
	}
	return n
}

type protoJSONUnmarshaler interface {
	UnmarshalProto([]byte) error
	UnmarshalJSON([]byte) error
}

type protoJSONMarshaler interface {
	MarshalProto() ([]byte, error)
	MarshalJSON() ([]byte, error)
}

// errMalformed is what a client (and the log) is told about a payload
// that does not decode. The decoders' own errors quote the bytes around the
// fault, which may be a prompt or a token, so they are never passed on.
var (
	errMalformedJSON  = errors.New("malformed OTLP/JSON payload")
	errMalformedProto = errors.New("malformed OTLP protobuf payload")
)

func unmarshal(m protoJSONUnmarshaler, body []byte, isJSON bool) error {
	if isJSON {
		if err := checkJSONDepth(body); err != nil {
			return err
		}
		if m.UnmarshalJSON(body) != nil {
			return errMalformedJSON
		}
		return nil
	}
	if m.UnmarshalProto(body) != nil {
		return errMalformedProto
	}
	return nil
}

func marshal(m protoJSONMarshaler, isJSON bool) ([]byte, error) {
	if isJSON {
		return m.MarshalJSON()
	}
	return m.MarshalProto()
}

// retryable is the gRPC error for back-pressure and storage failures:
// UNAVAILABLE with a RetryInfo delay, which OTLP exporters retry.
func (r *Receiver) retryable(msg string) error {
	st := status.New(codes.Unavailable, msg)
	if d, err := st.WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(r.cfg.RetryAfter)}); err == nil {
		st = d
	}
	return st.Err()
}

// authTap checks the token from the stream headers, before grpc-go reads
// and decodes the request message.
func (r *Receiver) authTap(ctx context.Context, info *tap.Info) (context.Context, error) {
	if !r.authRequired() {
		return r.admitStream(ctx, info)
	}
	var got string
	if v := info.Header.Get("authorization"); len(v) > 0 {
		got = v[0]
	}
	var client string
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		client = p.Addr.String()
	}
	if blocked, _ := r.badAuth.Blocked(client); blocked {
		if sig, ok := signalOf(info.FullMethodName); ok {
			r.stats.reject(sig, ReasonUnauthorized)
		}
		return ctx, status.Error(codes.ResourceExhausted, "too many failed ingest tokens; retry later")
	}
	if !r.authorized(got) {
		r.badAuth.Fail(client)
		if sig, ok := signalOf(info.FullMethodName); ok {
			r.stats.reject(sig, ReasonUnauthorized)
		}
		return ctx, status.Error(codes.Unauthenticated, "unauthorized")
	}
	return r.admitStream(ctx, info)
}

// exportMethods are the RPCs that buffer a message; only they take a slot.
var exportMethods = map[string]bool{
	"/opentelemetry.proto.collector.trace.v1.TraceService/Export":     true,
	"/opentelemetry.proto.collector.metrics.v1.MetricsService/Export": true,
	"/opentelemetry.proto.collector.logs.v1.LogsService/Export":       true,
}

type slotKey struct{}

// slot is an in-flight slot taken in the tap and released once, when the
// RPC ends (slotRelease).
type slot struct {
	once  sync.Once
	state atomic.Int32 // slotNew, slotTagged or slotOrphaned
	r     *Receiver
	sig   signal
	// read cancels the stream if the request message has not arrived
	// within ReadTimeout; stopped once it has (slotRelease).
	read *time.Timer
}

// errSlowMessage cancels a stream whose message did not arrive in time.
var errSlowMessage = errors.New("request message not received within the read timeout")

const (
	slotNew int32 = iota
	slotTagged
	slotOrphaned
)

func (s *slot) release() { s.once.Do(s.r.release) }

// admitStream applies Admit and takes an in-flight slot before grpc-go
// reads the request message, so a refused request costs no buffer.
func (r *Receiver) admitStream(ctx context.Context, info *tap.Info) (context.Context, error) {
	sig, known := signalOf(info.FullMethodName)
	if err := r.admit(); err != nil {
		if known {
			r.stats.reject(sig, ReasonDiskLow)
		}
		return ctx, r.retryable(err.Error())
	}
	if !exportMethods[info.FullMethodName] {
		return ctx, nil // unknown methods are answered without reading a message
	}
	if !r.acquire() {
		r.stats.reject(sig, ReasonOverloaded)
		return ctx, r.retryable("too many concurrent export requests")
	}
	sl := &slot{r: r, sig: sig}
	// The slot is taken before the message is read, so a client that
	// opens a stream and then sends nothing (or trickles) would hold it
	// forever: cancel the stream once ReadTimeout passes without the
	// whole message (the same bound the HTTP receiver puts on a body).
	ctx, cancel := context.WithCancelCause(ctx)
	sl.read = time.AfterFunc(r.cfg.ReadTimeout, func() {
		r.stats.reject(sig, ReasonTimeout)
		cancel(errSlowMessage)
	})
	// grpc-go can abort a stream after the tap without running a handler
	// or any stats callback (a deadline already past, e.g. grpc-timeout:
	// 1n). Until the RPC is tagged (the stats handler then owns the slot
	// and returns it at End), the slot is returned when the stream's
	// context ends. Once tagged, a cancelled context does not free it:
	// the handler may still hold the message.
	context.AfterFunc(ctx, func() {
		if sl.state.CompareAndSwap(slotNew, slotOrphaned) {
			sl.read.Stop()
			sl.release()
		}
	})
	return context.WithValue(ctx, slotKey{}, sl), nil
}

// slotRelease returns the tap's slot when the RPC ends, however it ends
// (handled, failed to decode, cancelled).
type slotRelease struct{}

func (slotRelease) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	if sl, ok := ctx.Value(slotKey{}).(*slot); ok {
		sl.state.CompareAndSwap(slotNew, slotTagged)
	}
	return ctx
}
func (slotRelease) HandleRPC(ctx context.Context, s stats.RPCStats) {
	if _, ok := s.(*stats.InPayload); ok {
		if sl, ok := ctx.Value(slotKey{}).(*slot); ok {
			sl.read.Stop() // the message is in: the handler may take as long as it needs
		}
	}
	if end, ok := s.(*stats.End); ok {
		if sl, ok := ctx.Value(slotKey{}).(*slot); ok {
			sl.read.Stop()
			if status.Code(end.Error) == codes.ResourceExhausted { // over the message limit, never reached a handler
				sl.r.stats.reject(sl.sig, ReasonTooLarge)
			}
			sl.release()
		}
	}
}
func (slotRelease) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }
func (slotRelease) HandleConn(context.Context, stats.ConnStats)                       {}

func (r *Receiver) authInterceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (resp any, err error) {
	// grpc-go does not recover handler panics; one bad record must not
	// take the process down.
	defer func() {
		if p := recover(); p != nil {
			r.log.Error("otlp grpc handler panic", "method", info.FullMethod, "panic", fmt.Sprint(p))
			resp, err = nil, status.Error(codes.Internal, "internal error")
		}
	}()
	if r.authRequired() {
		md, _ := metadata.FromIncomingContext(ctx)
		var got string
		if v := md.Get("authorization"); len(v) > 0 {
			got = v[0]
		}
		ok, source := r.authorize(got)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "unauthorized")
		}
		ctx = withSource(ctx, source)
	}
	if _, ok := ctx.Value(slotKey{}).(*slot); !ok {
		// Not admitted by the tap (should not happen): take a slot here.
		if !r.acquire() {
			return nil, r.retryable("too many concurrent export requests")
		}
		defer r.release()
	}
	return h(ctx, req)
}

type traceServer struct {
	ptraceotlp.UnimplementedGRPCServer
	r *Receiver
}

func (s *traceServer) Export(ctx context.Context, req ptraceotlp.ExportRequest) (ptraceotlp.ExportResponse, error) {
	if err := checkTraces(req.Traces()); err != nil {
		s.r.stats.reject(signalTraces, ReasonInvalid)
		return ptraceotlp.NewExportResponse(), status.Error(codes.InvalidArgument, err.Error())
	}
	resp, err := s.r.consumeTraces(ctx, req.Traces())
	if err != nil {
		s.r.stats.reject(signalTraces, ReasonStoreError)
		s.r.log.Warn("otlp grpc traces not stored", "err", err)
		return ptraceotlp.NewExportResponse(), s.r.retryable("temporarily unable to store telemetry")
	}
	s.r.stats.accepted[signalTraces].Add(1)
	return resp, nil
}

type metricServer struct {
	pmetricotlp.UnimplementedGRPCServer
	r *Receiver
}

func (s *metricServer) Export(ctx context.Context, req pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error) {
	if err := checkMetrics(req.Metrics()); err != nil {
		s.r.stats.reject(signalMetrics, ReasonInvalid)
		return pmetricotlp.NewExportResponse(), status.Error(codes.InvalidArgument, err.Error())
	}
	resp, err := s.r.consumeMetrics(ctx, req.Metrics())
	if err != nil {
		s.r.stats.reject(signalMetrics, ReasonStoreError)
		s.r.log.Warn("otlp grpc metrics not stored", "err", err)
		return pmetricotlp.NewExportResponse(), s.r.retryable("temporarily unable to store telemetry")
	}
	s.r.stats.accepted[signalMetrics].Add(1)
	return resp, nil
}

type logServer struct {
	plogotlp.UnimplementedGRPCServer
	r *Receiver
}

func (s *logServer) Export(ctx context.Context, req plogotlp.ExportRequest) (plogotlp.ExportResponse, error) {
	if err := checkLogs(req.Logs()); err != nil {
		s.r.stats.reject(signalLogs, ReasonInvalid)
		return plogotlp.NewExportResponse(), status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.r.consumeLogs(ctx, req.Logs()); err != nil {
		s.r.stats.reject(signalLogs, ReasonStoreError)
		s.r.log.Warn("otlp grpc logs not stored", "err", err)
		return plogotlp.NewExportResponse(), s.r.retryable("temporarily unable to store telemetry")
	}
	s.r.stats.accepted[signalLogs].Add(1)
	return plogotlp.NewExportResponse(), nil
}

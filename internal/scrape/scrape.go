// Package scrape pulls Prometheus text-format metrics from inference servers
// and GPU/power exporters (DESIGN.md §6.2) and turns them into model metric
// points. Server-specific interpretation lives in profiles (llamacpp.go, …).
//
// We parse with prometheus/common/expfmt rather than embedding the
// collector's prometheusreceiver, which alone adds ~65 MB to the binary
// (docs/adr/0001).
package scrape

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	pmodel "github.com/prometheus/common/model"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Parse reads Prometheus text exposition and returns one point per sample.
// Every point gets the label "endpoint" and runtime = source. Histograms and
// summaries are reduced to _sum and _count.
//
// An exposition with more than MaxSamples sample lines is refused as a
// whole, before it is fully parsed (see MaxSamples).
func Parse(r io.Reader, source, endpoint string, at time.Time) ([]model.MetricPoint, error) {
	p := expfmt.NewTextParser(pmodel.LegacyValidation)
	lr := &sampleLimitReader{r: r, left: MaxSamples, atStart: true}
	fams, err := p.TextToMetricFamilies(lr)
	if lr.over {
		return nil, errTooManySamples
	}
	if err != nil {
		return nil, err
	}
	var out []model.MetricPoint
	add := func(name string, v float64, temporality string, lp []*dto.LabelPair) {
		labels := map[string]string{"endpoint": endpoint}
		for _, l := range lp {
			labels[l.GetName()] = l.GetValue()
		}
		out = append(out, model.MetricPoint{Name: name, Runtime: source, Time: at, Value: v, Temporality: temporality, Labels: labels, Scraped: true})
	}
	for name, f := range fams {
		for _, m := range f.GetMetric() {
			switch f.GetType() {
			case dto.MetricType_COUNTER:
				add(name, m.GetCounter().GetValue(), "cumulative", m.GetLabel())
			case dto.MetricType_GAUGE:
				add(name, m.GetGauge().GetValue(), "", m.GetLabel())
			case dto.MetricType_UNTYPED:
				add(name, m.GetUntyped().GetValue(), "", m.GetLabel())
			case dto.MetricType_HISTOGRAM:
				add(name+"_sum", m.GetHistogram().GetSampleSum(), "cumulative", m.GetLabel())
				add(name+"_count", float64(m.GetHistogram().GetSampleCount()), "cumulative", m.GetLabel())
			case dto.MetricType_SUMMARY:
				add(name+"_sum", m.GetSummary().GetSampleSum(), "cumulative", m.GetLabel())
				add(name+"_count", float64(m.GetSummary().GetSampleCount()), "cumulative", m.GetLabel())
			}
		}
	}
	return out, nil
}

// Profiles name how a target is scraped and interpreted.
const (
	ProfileGeneric  = "generic"  // any Prometheus text endpoint
	ProfileLlamaCpp = "llamacpp" // llama.cpp /metrics, plus /slots
	ProfileVLLM     = "vllm"     // vLLM /metrics
	ProfileOllama   = "ollama"   // Ollama /api/ps poller (no /metrics)
)

// Profiles lists the known profiles.
var Profiles = []string{ProfileGeneric, ProfileLlamaCpp, ProfileVLLM, ProfileOllama}

// Target is one endpoint to scrape.
type Target struct {
	Name    string // endpoint label, e.g. "gpu-desktop"
	URL     string // metrics URL (Ollama: the server base URL or its /api/ps)
	Profile string // one of Profiles; "" means generic
	// Interval overrides the scraper's interval for this target.
	Interval time.Duration
	// NoSlots turns off /slots polling for a llamacpp target (servers
	// started with --no-slots answer 501).
	NoSlots bool
	// SlotsURL overrides the /slots URL derived from URL.
	SlotsURL string
	// Host names the machine the endpoint runs on when the URL's host
	// does not (a Service name, an IP). Display and joins only.
	Host string
	// Aliases are other names model calls use for this endpoint, e.g. the
	// worker name a gateway reports as server.address. Joins only.
	Aliases []string
}

func (t Target) slotsURL() string {
	if t.SlotsURL != "" {
		return t.SlotsURL
	}
	return siblingURL(t.URL, "/metrics", "/slots")
}

// siblingURL replaces a trailing path suffix (or appends the new path when
// the URL has no path).
func siblingURL(raw, from, to string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	switch {
	case strings.HasSuffix(u.Path, from):
		u.Path = strings.TrimSuffix(u.Path, from) + to
	case u.Path == "" || u.Path == "/":
		u.Path = to
	case !strings.HasSuffix(u.Path, to):
		u.Path = strings.TrimSuffix(u.Path, "/") + to
	}
	return u.String()
}

func (t Target) source() string {
	if t.Profile == "" {
		return "prometheus"
	}
	return t.Profile
}

// Writer receives scraped points (pipeline.Pipeline satisfies it).
type Writer interface {
	Write(ctx context.Context, b model.Batch) error
}

// Scraper polls targets on an interval.
type Scraper struct {
	Targets  []Target
	Interval time.Duration
	Client   *http.Client
	Out      Writer
	Log      *slog.Logger
}

// MaxBodyBytes bounds one scraped response body.
const MaxBodyBytes = 16 << 20

// MaxSamples bounds the sample lines in one scrape, like Prometheus'
// sample_limit. Under MaxBodyBytes a body of tiny series still expands to
// a million points (over a gigabyte of allocations) written on every
// interval; real inference servers expose a few thousand.
const MaxSamples = 100_000

var errTooManySamples = fmt.Errorf("exposition has more than %d samples", MaxSamples)

// sampleLimitReader fails the read once the text has more than left sample
// lines (non-blank lines whose first non-blank byte is not '#'; histogram
// buckets count), so the parser stops instead of building every family
// first.
type sampleLimitReader struct {
	r       io.Reader
	left    int
	atStart bool
	over    bool
}

func (l *sampleLimitReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	for i := 0; i < n; i++ {
		c := p[i]
		if l.atStart && c != '\n' && c != '#' && c != ' ' && c != '\t' {
			l.left--
			if l.left < 0 {
				l.over = true
				return i, errTooManySamples
			}
		}
		l.atStart = c == '\n' || (l.atStart && (c == ' ' || c == '\t'))
	}
	return n, err
}

func (s *Scraper) client() *http.Client {
	if s.Client == nil {
		return &http.Client{Timeout: 5 * time.Second, CheckRedirect: sameHostRedirect}
	}
	if s.Client.CheckRedirect != nil {
		return s.Client
	}
	c := *s.Client // a supplied client without a policy still gets ours
	c.CheckRedirect = sameHostRedirect
	return &c
}

// sameHostRedirect follows a redirect only to the target's own host, so a
// target cannot point the scraper at another (internal) service, and never
// from https to plain http, so a TLS target cannot downgrade the scrape to
// clear text (on its own host or not).
func sameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("redirect to another host (%s) refused", RedactURL(req.URL.String()))
	}
	for _, v := range via {
		if v.URL.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("redirect from https to %s (%s) refused", req.URL.Scheme, RedactURL(req.URL.String()))
		}
	}
	return nil
}

// limitedBody fails a read past MaxBodyBytes instead of truncating, so an
// oversized response is an error rather than a partial parse.
type limitedBody struct {
	rc io.ReadCloser
	n  int64
}

func (l *limitedBody) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, fmt.Errorf("response body over %d bytes", MaxBodyBytes)
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.rc.Read(p)
	l.n -= int64(n)
	if l.n <= 0 && err == nil {
		var one [1]byte
		if m, _ := l.rc.Read(one[:]); m > 0 {
			return n, fmt.Errorf("response body over %d bytes", MaxBodyBytes)
		}
	}
	return n, err
}

func (l *limitedBody) Close() error { return l.rc.Close() }

func (s *Scraper) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// RedactURL is a scrape target URL fit for logs and errors: scheme, host
// and path, with any userinfo and query (where exporters and gateways take
// credentials: user:pass@, ?token=, ?key=) replaced.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<unparsable URL>"
	}
	r := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	if u.User != nil {
		r.User = url.User("xxxxx")
	}
	out := r.String()
	if u.RawQuery != "" {
		out += "?xxxxx"
	}
	return out
}

// get fetches u and returns the body; the caller closes it. Errors name
// the URL redacted (RedactURL).
func (s *Scraper) get(ctx context.Context, u, accept string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid URL", RedactURL(u))
	}
	req.Header.Set("Accept", accept)
	resp, err := s.client().Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return nil, fmt.Errorf("%s %s: %w", ue.Op, RedactURL(u), ue.Err)
		}
		return nil, fmt.Errorf("%s: %w", RedactURL(u), err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: status %d", RedactURL(u), resp.StatusCode)
	}
	return &limitedBody{rc: resp.Body, n: MaxBodyBytes}, nil
}

// Once scrapes one target. For llamacpp targets it also polls /slots; a
// /slots failure is logged and does not fail the scrape.
func (s *Scraper) Once(ctx context.Context, t Target) ([]model.MetricPoint, error) {
	now := time.Now()
	if t.Profile == ProfileOllama {
		body, err := s.get(ctx, siblingURL(t.URL, "/api/ps", "/api/ps"), "application/json")
		if err != nil {
			return nil, err
		}
		defer body.Close()
		models, err := ParseOllamaPS(body)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", RedactURL(t.URL), err)
		}
		return OllamaPoints(models, t.Name, now), nil
	}
	body, err := s.get(ctx, t.URL, "text/plain;version=0.0.4")
	if err != nil {
		return nil, err
	}
	pts, err := Parse(body, t.source(), t.Name, now)
	body.Close()
	if err != nil {
		return nil, err
	}
	if t.Profile == ProfileLlamaCpp && !t.NoSlots {
		slots, err := s.slots(ctx, t)
		if err != nil {
			s.logger().Debug("llama.cpp /slots unavailable", "target", t.Name, "err", err)
		} else {
			pts = append(pts, SlotPoints(slots, t.Name, now)...)
		}
	}
	return pts, nil
}

func (s *Scraper) slots(ctx context.Context, t Target) ([]LlamaSlot, error) {
	body, err := s.get(ctx, t.slotsURL(), "application/json")
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return ParseSlots(body)
}

// scrapeAndWrite scrapes t once and writes its points plus an "up" sample,
// which is recorded either way so liveness views work.
func (s *Scraper) scrapeAndWrite(ctx context.Context, t Target) {
	pts, err := s.Once(ctx, t)
	up := 1.0
	if err != nil {
		up = 0
		s.logger().Warn("scrape failed", "target", t.Name, "err", err)
	}
	pts = append(pts, model.MetricPoint{Name: "up", Runtime: t.source(), Time: time.Now(), Value: up,
		Labels: map[string]string{"endpoint": t.Name}, Scraped: true})
	if err := s.Out.Write(ctx, model.Batch{Metrics: pts}); err != nil && ctx.Err() == nil {
		s.logger().Warn("scrape write failed", "target", t.Name, "err", err)
	}
}

// Run scrapes every target on its interval until ctx is done. Each target
// has its own loop, so a slow or dead endpoint never delays the others.
func (s *Scraper) Run(ctx context.Context) {
	iv := s.Interval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	var wg sync.WaitGroup
	for _, t := range s.Targets {
		every := t.Interval
		if every <= 0 {
			every = iv
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(every)
			defer tick.Stop()
			for {
				s.scrapeAndWrite(ctx, t)
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		}()
	}
	wg.Wait()
}

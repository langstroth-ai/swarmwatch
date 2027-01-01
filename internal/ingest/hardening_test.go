package ingest_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

// blockSink blocks every call until release is closed; failSink fails.
type blockSink struct {
	entered chan struct{}
	release chan struct{}
	fail    error
}

func (b *blockSink) wait() error {
	if b.entered != nil {
		b.entered <- struct{}{}
		<-b.release
	}
	return b.fail
}
func (b *blockSink) ConsumeTraces(context.Context, ptrace.Traces) error    { return b.wait() }
func (b *blockSink) ConsumeMetrics(context.Context, pmetric.Metrics) error { return b.wait() }
func (b *blockSink) ConsumeLogs(context.Context, plog.Logs) error          { return b.wait() }

func startWith(t *testing.T, cfg ingest.Config, sink ingest.Sink) (grpcAddr, httpURL string) {
	t.Helper()
	if cfg.GRPCAddr == "" {
		cfg.GRPCAddr = "127.0.0.1:0"
	}
	if cfg.HTTPAddr == "" {
		cfg.HTTPAddr = "127.0.0.1:0"
	}
	r := ingest.New(cfg, sink, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Shutdown(context.Background()) })
	a := r.Addrs()
	return strings.TrimPrefix(a[0], "grpc://"), a[1]
}

func oneSpan(valid bool) []byte {
	td := ptrace.NewTraces()
	ss := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
	good := ss.Spans().AppendEmpty()
	good.SetTraceID(pcommon.TraceID{1})
	good.SetSpanID(pcommon.SpanID{1})
	if !valid {
		ss.Spans().AppendEmpty().SetName("no ids")
	}
	b, _ := ptraceotlp.NewExportRequestFromTraces(td).MarshalProto()
	return b
}

type result struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

func post(t *testing.T, url string, body []byte) result {
	t.Helper()
	resp, err := http.Post(url, "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return result{resp.StatusCode, resp.Header, buf.Bytes()}
}

func TestPartialSuccessRejectsSpansWithoutIDs(t *testing.T) {
	sink := &countSink{}
	_, httpURL := startWith(t, ingest.Config{}, sink)
	resp := post(t, httpURL+"/v1/traces", oneSpan(false))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	out := ptraceotlp.NewExportResponse()
	if err := out.UnmarshalProto(resp.Body); err != nil {
		t.Fatal(err)
	}
	if out.PartialSuccess().RejectedSpans() != 1 || out.PartialSuccess().ErrorMessage() == "" {
		t.Errorf("partial success = %d %q", out.PartialSuccess().RejectedSpans(), out.PartialSuccess().ErrorMessage())
	}
	if sink.spans != 1 {
		t.Errorf("sink got %d spans, want the valid one", sink.spans)
	}
}

func TestPartialSuccessUnsupportedMetricPoints(t *testing.T) {
	_, httpURL := startWith(t, ingest.Config{}, &countSink{})
	md := pmetric.NewMetrics()
	m := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName("s")
	m.SetEmptySummary().DataPoints().AppendEmpty()
	body, _ := pmetricotlp.NewExportRequestFromMetrics(md).MarshalProto()
	resp := post(t, httpURL+"/v1/metrics", body)
	out := pmetricotlp.NewExportResponse()
	if err := out.UnmarshalProto(resp.Body); err != nil || out.PartialSuccess().RejectedDataPoints() != 1 {
		t.Errorf("rejected points = %d, %v", out.PartialSuccess().RejectedDataPoints(), err)
	}
}

func TestPerSignalBodyLimit(t *testing.T) {
	_, httpURL := startWith(t, ingest.Config{MaxTraceBytes: 8}, &countSink{})
	if resp := post(t, httpURL+"/v1/traces", oneSpan(true)); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("traces over limit: status %d, want 413", resp.StatusCode)
	}
	if resp := post(t, httpURL+"/v1/logs", []byte{}); resp.StatusCode != http.StatusOK {
		t.Errorf("logs under their own limit: status %d", resp.StatusCode)
	}
}

func TestBackPressureHTTPAndGRPC(t *testing.T) {
	sink := &blockSink{entered: make(chan struct{}, 1), release: make(chan struct{})}
	grpcAddr, httpURL := startWith(t, ingest.Config{MaxInFlight: 1, RetryAfter: 3 * time.Second}, sink)
	done := make(chan struct{})
	go func() {
		resp, err := http.Post(httpURL+"/v1/traces", "application/x-protobuf", bytes.NewReader(oneSpan(true)))
		if err == nil {
			resp.Body.Close()
		}
		close(done)
	}()
	<-sink.entered // the only slot is taken
	resp := post(t, httpURL+"/v1/traces", oneSpan(true))
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "3" {
		t.Errorf("busy: status %d Retry-After %q, want 503 and 3", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = ptraceotlp.NewGRPCClient(conn).Export(context.Background(), ptraceotlp.NewExportRequest())
	st := status.Convert(err)
	if st.Code() != codes.Unavailable {
		t.Fatalf("grpc busy: %v, want UNAVAILABLE", err)
	}
	var delay time.Duration
	for _, d := range st.Details() {
		if ri, ok := d.(*errdetails.RetryInfo); ok {
			delay = ri.RetryDelay.AsDuration()
		}
	}
	if delay != 3*time.Second {
		t.Errorf("RetryInfo delay = %v", delay)
	}
	close(sink.release)
	<-done
}

// A sink failure is the server's problem: retryable, not 400.
func TestStoreFailureIsRetryable(t *testing.T) {
	_, httpURL := startWith(t, ingest.Config{}, &blockSink{fail: errors.New("database is locked")})
	resp := post(t, httpURL+"/v1/traces", oneSpan(true))
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Errorf("status %d Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if resp := post(t, httpURL+"/v1/traces", []byte("garbage")); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed payload status %d, want 400", resp.StatusCode)
	}
}

func TestPlaintextOnlyOnLoopback(t *testing.T) {
	r := ingest.New(ingest.Config{HTTPAddr: "0.0.0.0:0"}, &countSink{}, nil)
	if err := r.Start(); !errors.Is(err, ingest.ErrInsecure) {
		t.Fatalf("plaintext on 0.0.0.0: %v, want ErrInsecure", err)
	}
	r = ingest.New(ingest.Config{HTTPAddr: "0.0.0.0:0", AllowInsecure: true, AllowNoToken: true}, &countSink{}, nil)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	r.Shutdown(context.Background())
	for addr, want := range map[string]bool{"127.0.0.1:4317": true, "[::1]:1": true, "localhost:1": true, ":4317": false, "10.1.2.3:1": false} {
		if got := ingest.IsLoopback(addr); got != want {
			t.Errorf("IsLoopback(%q) = %v", addr, got)
		}
	}
}

func TestTLS(t *testing.T) {
	certFile, keyFile, pool := selfSigned(t)
	sink := &countSink{}
	grpcAddr, httpsURL := startWith(t, ingest.Config{GRPCAddr: "0.0.0.0:0", HTTPAddr: "0.0.0.0:0", TLSCertFile: certFile, TLSKeyFile: keyFile, AllowNoToken: true}, sink)
	if !strings.HasPrefix(httpsURL, "https://") {
		t.Fatalf("addr %s", httpsURL)
	}
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(httpsURL, "https://"))
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := cl.Post("https://localhost:"+port+"/v1/traces", "application/x-protobuf", bytes.NewReader(oneSpan(true)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, gport, _ := net.SplitHostPort(grpcAddr)
	conn, err := grpc.NewClient("localhost:"+gport, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool})))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	td := ptrace.NewTraces()
	sp := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	sp.SetTraceID(pcommon.TraceID{2})
	sp.SetSpanID(pcommon.SpanID{2})
	if _, err := ptraceotlp.NewGRPCClient(conn).Export(context.Background(), ptraceotlp.NewExportRequestFromTraces(td)); err != nil {
		t.Fatal(err)
	}
	if sink.spans != 2 {
		t.Errorf("spans over TLS = %d", sink.spans)
	}
}

func selfSigned(t *testing.T) (certFile, keyFile string, pool *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
	cert, _ := x509.ParseCertificate(der)
	pool = x509.NewCertPool()
	pool.AddCert(cert)
	return certFile, keyFile, pool
}

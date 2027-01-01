package main

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/langstroth-ai/swarmwatch/internal/api"
)

// defaultOTLPGRPCURL is the default gRPC receiver as senders dial it: the
// connect commands leave out -grpc when the server uses it.
const defaultOTLPGRPCURL = "http://127.0.0.1:4317"

// Reach values of api.Setup: what the connect URLs mean.
const (
	reachLoopback    = "loopback"    // bound to loopback: the URLs work on this machine
	reachAdvertised  = "advertised"  // -otlp-advertise-grpc/-http: what the operator told senders to use
	reachNetwork     = "network"     // bound to one network address: the URLs name it
	reachUnspecified = "unspecified" // bound to every interface: the URLs name this host, maybe not reachable
)

// parseAdvertise checks an -otlp-advertise-* value: an http or https URL
// with a host and no credentials, path, query or fragment. It returns the
// URL without a trailing slash.
func parseAdvertise(flagName, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("-%s %q: %w", flagName, raw, err)
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return "", fmt.Errorf("-%s %q: want an http:// or https:// URL", flagName, raw)
	case u.Host == "":
		return "", fmt.Errorf("-%s %q: no host", flagName, raw)
	case u.User != nil:
		return "", fmt.Errorf("-%s: credentials do not belong in an advertised URL (senders send the ingest token as a header)", flagName)
	case strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "":
		return "", fmt.Errorf("-%s %q: give the base URL only (scheme, host and port)", flagName, raw)
	case !advertisableHost(u.Host):
		// The URL is pasted into shell commands (the UI's connect
		// commands, serve's Next: lines): only a DNS name or an IP address
		// and a numeric port.
		return "", fmt.Errorf("-%s %q: the host must be a DNS name or an IP address, with an optional numeric port", flagName, raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

const hostChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-"

// advertisableHost reports whether hostport is a DNS name, an IPv4
// address or a bracketed IPv6 address, with an optional numeric port.
func advertisableHost(hostport string) bool {
	host, port := hostport, ""
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		host, port = h, p
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return true
	}
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !strings.ContainsRune(hostChars, c) {
				return false
			}
		}
	}
	return true
}

// fillOTLPSetup sets the receiver addresses, sender URLs and reach of s
// from the receivers' bound addresses (recv.Addrs(): grpc://, http:// or
// https:// host:port), whether OTLP serves TLS, and the advertised URLs
// (already checked by parseAdvertise; empty when not set).
func fillOTLPSetup(s *api.Setup, addrs []string, tlsOn bool, advGRPC, advHTTP string) {
	scheme := "http://"
	if tlsOn {
		scheme = "https://"
	}
	reach := ""
	for _, a := range addrs {
		kind, hostPort, _ := strings.Cut(a, "://")
		var addr, link *string
		adv := ""
		switch kind {
		case "grpc":
			addr, link, adv = &s.OTLPGRPC, &s.OTLPGRPCURL, advGRPC
		case "http", "https":
			addr, link, adv = &s.OTLPHTTP, &s.OTLPHTTPURL, advHTTP
		default:
			continue
		}
		*addr = clientAddr(hostPort)
		if adv != "" {
			*link = adv
			reach = reachAdvertised
			continue
		}
		*link = scheme + *addr
		if reach == reachAdvertised {
			continue
		}
		host, _, _ := net.SplitHostPort(hostPort)
		ip := net.ParseIP(host)
		switch {
		case host == "" || (ip != nil && ip.IsUnspecified()):
			reach = reachUnspecified
		case reach != reachUnspecified && (host == "localhost" || (ip != nil && ip.IsLoopback())):
			if reach == "" {
				reach = reachLoopback
			}
		case reach != reachUnspecified:
			reach = reachNetwork
		}
	}
	s.Reach = reach
}

// nextInfo is what serve's "Next:" lines are built from.
type nextInfo struct {
	ui, grpc, http string // grpc, http: sender URLs (with scheme)
	reach          string // api.Setup.Reach
	demo, empty    bool
	token, opened  bool
	dataDir        string
}

// envCommand is the eval line that points Claude Code at a gRPC receiver
// (its URL, with scheme).
func envCommand(grpcURL string) string {
	if grpcURL == "" || grpcURL == defaultOTLPGRPCURL {
		return `eval "$(swarmwatch env claude-code)"`
	}
	return `eval "$(swarmwatch env -grpc ` + shellQuote(grpcURL) + ` claude-code)"`
}

// wrapCommand is the wrap line that runs Claude Code against a gRPC
// receiver (its URL, with scheme).
func wrapCommand(grpcURL string) string {
	if grpcURL == "" || grpcURL == defaultOTLPGRPCURL {
		return "swarmwatch wrap -- claude"
	}
	return "swarmwatch wrap -grpc " + shellQuote(grpcURL) + " -- claude"
}

// writeNext prints the short "what now" block after serve's addresses: on
// an empty database, how to connect an agent (or try the demo); on a demo
// database, that the data is synthetic and how to start for real.
func writeNext(w io.Writer, n nextInfo) {
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	line := func(cmd, why string) { fmt.Fprintf(tw, "  %s\t%s\n", cmd, why) }
	openLine := func() {
		if !n.opened {
			line("open "+n.ui, "the UI (or start with --open)")
		}
	}
	switch {
	case n.demo:
		fmt.Fprintln(w, "Demo data: synthetic, re-anchored to now. Nothing here is yours, and no receivers are open.")
		fmt.Fprintln(w, "Next:")
		openLine()
		line("swarmwatch serve --open", "your own server, for your own agents (its own data directory)")
		line("rm -r "+shellQuote(n.dataDir), "remove the demo when done (or Clear demo in the UI)")
	case n.empty:
		fmt.Fprintln(w, "No runs yet. Content (prompts, replies, tool I/O) is dropped on ingest; identities are hashed.")
		fmt.Fprintln(w, "Next:")
		openLine()
		if n.grpc != "" {
			line(envCommand(n.grpc), "point Claude Code at it in this shell (also copilot-cli, gemini-cli)")
			line(wrapCommand(n.grpc), "or run an agent with telemetry on, linked to its launcher")
			if n.reach == reachUnspecified {
				line("serve -otlp-advertise-grpc URL", "OTLP listens on every interface: from another machine use this host's name; advertise it so the UI shows it")
			}
		}
		if n.token {
			line("swarmwatch help agents", "this server needs an ingest token: how to send it")
		}
		line("swarmwatch demo", "just looking? a separate demo with synthetic data")
	default:
		if n.opened {
			return
		}
		fmt.Fprintln(w, "Next:")
		openLine()
	}
	_ = tw.Flush()
}

// openBrowser opens url in the default browser without waiting for it.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// browserURL is the UI address to open or print for a listen address: an
// unspecified host (0.0.0.0, ::) becomes 127.0.0.1, which a browser on
// this machine can reach.
func browserURL(listen string) string {
	return "http://" + clientAddr(listen)
}

// clientAddr is the host:port a client on this machine dials for a bound
// address: an unspecified host (0.0.0.0, ::) becomes 127.0.0.1.
func clientAddr(bound string) string {
	host, port, err := net.SplitHostPort(bound)
	if err != nil {
		return bound
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

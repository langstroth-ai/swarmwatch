package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
)

// envHostName names this machine for env and wrap (-host-name).
const envHostName = "SWARMWATCH_HOST_NAME"

// hostNameNone turns the host name off (-host-name none).
const hostNameNone = "none"

// hostNameUsage is the -host-name flag's help, shared by env and wrap.
const hostNameUsage = "this machine's name in swarmwatch, added to OTEL_RESOURCE_ATTRIBUTES as host.name and " +
	"swarmwatch.host.name unless they are already set there; 'none' adds nothing " +
	"(env " + envHostName + "; default: the OS hostname, lower-cased, without .local)"

// friendlyHost is the name env and wrap stamp: the flag (which defaults
// from SWARMWATCH_HOST_NAME) as given, else the normalised OS hostname.
// "none" returns "".
func friendlyHost(flagVal string) string {
	v := strings.TrimSpace(flagVal)
	switch {
	case strings.EqualFold(v, hostNameNone):
		return ""
	case v != "":
		return v
	}
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return hostattr.Normalize(h)
}

// mergeHostAttrs adds the machine name to an OTEL_RESOURCE_ATTRIBUTES
// value. Every other entry is kept, in order; a key that appears twice
// keeps its last value at its first position (what SDKs read). Precedence:
// a swarmwatch.host.name already there stays; else an explicit host.name
// there is copied into swarmwatch.host.name (so it survives SDKs that
// overwrite host.name with the OS hostname); else host is used. host.name
// is added, with the chosen name, only when it is missing. host == ""
// adds nothing.
func mergeHostAttrs(existing, host string) string {
	var keys []string
	vals := map[string]string{}
	var raw []string // entries without a key, kept verbatim
	for _, part := range strings.Split(existing, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			raw = append(raw, part)
			continue
		}
		if _, seen := vals[k]; !seen {
			keys = append(keys, k)
		}
		vals[k] = strings.TrimSpace(v)
	}
	if host != "" {
		explicit := decodeAttr(vals[hostattr.AttrOTel])
		chosen := decodeAttr(vals[hostattr.AttrChosen])
		if chosen == "" {
			chosen = firstNonEmptyStr(explicit, host)
			put(&keys, vals, hostattr.AttrChosen, encodeAttr(chosen))
		}
		if explicit == "" {
			put(&keys, vals, hostattr.AttrOTel, encodeAttr(chosen))
		}
	}
	out := make([]string, 0, len(keys)+len(raw))
	for _, k := range keys {
		out = append(out, k+"="+vals[k])
	}
	return strings.Join(append(out, raw...), ",")
}

func put(keys *[]string, vals map[string]string, k, v string) {
	if _, ok := vals[k]; !ok {
		*keys = append(*keys, k)
	}
	vals[k] = v
}

func decodeAttr(v string) string {
	if d, err := url.PathUnescape(v); err == nil {
		return strings.TrimSpace(d)
	}
	return strings.TrimSpace(v)
}

// encodeAttr percent-encodes a resource attribute value as the
// OTEL_RESOURCE_ATTRIBUTES format requires (',', '=', spaces, '%' ...).
func encodeAttr(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

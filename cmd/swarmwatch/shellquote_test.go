package main

import (
	"os/exec"
	"testing"
)

// env/wrap -print-env output is meant for eval. Values (flags, inherited
// OTEL_RESOURCE_ATTRIBUTES) must round-trip through the shell unchanged and
// never run anything.
func TestShellQuoteRoundTrips(t *testing.T) {
	for _, v := range []string{"plain", "a;touch /nonexistent/pwned", "x|y", "a&&b", "$(id)", "`id`", "a'b", "new\nline", "*", "~", "a#b", "(x)", "<y>", ""} {
		out, err := exec.Command("sh", "-c", "export X="+shellQuote(v)+"\nprintf %s \"$X\"").Output()
		if err != nil {
			t.Errorf("%q: %v", v, err)
			continue
		}
		if string(out) != v {
			t.Errorf("%q round-tripped as %q", v, out)
		}
	}
}

package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Login attempts are charged to the client: the TCP peer, or behind a
// trusted proxy the right-most untrusted X-Forwarded-For hop. A client
// cannot dodge the limit by forging X-Forwarded-For.
func TestClientAddr(t *testing.T) {
	trusted, err := ParseCIDRs("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ peer, xff, want string }{
		{"203.0.113.9:5555", "1.2.3.4", "203.0.113.9"},              // untrusted peer: header ignored
		{"10.0.0.2:5555", "1.2.3.4, 198.51.100.7", "198.51.100.7"},  // right-most untrusted hop
		{"10.0.0.2:5555", "198.51.100.7, 10.0.0.3", "198.51.100.7"}, // skip trusted hops
		{"10.0.0.2:5555", "", "10.0.0.2"},                           // no header
		{"10.0.0.2:5555", "garbage", "10.0.0.2"},                    // unparsable
		{"[::ffff:203.0.113.9]:1", "", "203.0.113.9"},               // v4-mapped
	} {
		r := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		r.RemoteAddr = c.peer
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := clientAddr(r, trusted); got != c.want {
			t.Errorf("peer %s xff %q: %s, want %s", c.peer, c.xff, got, c.want)
		}
	}
}

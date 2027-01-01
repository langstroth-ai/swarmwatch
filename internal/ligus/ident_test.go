package ligus

import "testing"

// Non-identifier values (a guard source that is an email or hostname, a
// free-text lease holder) are replaced by an opaque hash. A plain SHA-256
// of a low-entropy value is reversible by hashing candidates, so the hash
// must be keyed per install: the same input under two keys must differ,
// and neither may equal the unkeyed hash.
func TestOpaqueIdentifierIsKeyed(t *testing.T) {
	const v = "alice@example.com"
	unkeyed := "x:" + hexHash("ligus|ident|"+v, 16)
	a := NewMapper(MapperConfig{HashKey: []byte("install-a")}).ident(v)
	b := NewMapper(MapperConfig{HashKey: []byte("install-b")}).ident(v)
	if a == unkeyed || b == unkeyed {
		t.Errorf("identifier hash is not keyed: %s", a)
	}
	if a == b {
		t.Errorf("two installs share the identifier hash %s", a)
	}
	if a[:2] != "x:" {
		t.Errorf("prefix: %s", a)
	}
	if got := NewMapper(MapperConfig{HashKey: []byte("k")}).ident("github"); got != "github" {
		t.Errorf("slug changed: %s", got)
	}
}

// Ligus device, host, agent and member ids are pseudonymised with the same
// install key: the pseudonym is keyed (two installs disagree, and neither
// matches the unkeyed fallback), stable for one install, case-insensitive
// for UUIDs, UUIDv8-shaped, and never the raw id.
func TestPseudoIDIsKeyed(t *testing.T) {
	const raw = "40000000-0000-4000-8000-000000000001"
	a, b := PseudoID([]byte("install-a"), raw), PseudoID([]byte("install-b"), raw)
	if a == b || a == PseudoID(nil, raw) || a == raw {
		t.Errorf("pseudonym is not keyed: %s %s", a, b)
	}
	if a != PseudoID([]byte("install-a"), " "+raw+" ") || a != PseudoID([]byte("install-a"), raw) {
		t.Errorf("pseudonym is not stable")
	}
	if PseudoID([]byte("k"), "AB000000-0000-4000-8000-00000000000F") != PseudoID([]byte("k"), "ab000000-0000-4000-8000-00000000000f") {
		t.Errorf("UUID case changes the pseudonym")
	}
	if !IsUUID(a) || a[14] != '8' || PseudoID([]byte("k"), "") != "" {
		t.Errorf("shape: %q", a)
	}
	// Ident's opaque hash and the pseudonym are separate domains.
	if NewMapper(MapperConfig{HashKey: []byte("k")}).pid("relay") == "relay" {
		t.Errorf("a slug-shaped id kept raw")
	}
	if l := AgentLabel(a); l != "agent-"+a[:6] || AgentLabel("") != PrimaryAgent || AgentLabel(PrimaryAgent) != PrimaryAgent {
		t.Errorf("label %s", l)
	}
}

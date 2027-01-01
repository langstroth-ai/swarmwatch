package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

// MinTokenLen is the shortest API token accepted (openssl rand -hex 16).
const MinTokenLen = 32

type tokenEntry struct {
	name   string
	role   Role
	digest [sha256.Size]byte
}

// tokenStore holds the token-mode principals, read from a directory: one
// file per principal, named after it, holding "<role>:<token>". Only token
// digests are kept.
type tokenStore struct {
	dir     string
	mu      sync.RWMutex
	entries []tokenEntry
}

// load re-reads the directory. A directory read error keeps the previous
// set; a bad file is skipped (and reported), so it never blocks the
// revocation of another token.
func (s *tokenStore) load() (n int, errs []error, err error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, nil, err
	}
	var out []tokenEntry
	seen := map[[sha256.Size]byte]string{}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue // a mounted Secret's ..data links
		}
		p := filepath.Join(s.dir, name)
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		roleStr, tok, ok := strings.Cut(strings.TrimSpace(string(b)), ":")
		if !ok {
			errs = append(errs, fmt.Errorf("%s: want <role>:<token>", name))
			continue
		}
		role, err := ParseRole(roleStr)
		if err != nil || role == RoleNone {
			errs = append(errs, fmt.Errorf("%s: want role viewer, editor or admin", name))
			continue
		}
		tok = strings.TrimSpace(tok)
		if strings.IndexFunc(tok, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			errs = append(errs, fmt.Errorf("%s: want one <role>:<token>; the token holds whitespace or a second line", name))
			continue
		}
		if len(tok) < MinTokenLen {
			errs = append(errs, fmt.Errorf("%s: token shorter than %d characters", name, MinTokenLen))
			continue
		}
		d := sha256.Sum256([]byte(tok))
		if other, dup := seen[d]; dup {
			errs = append(errs, fmt.Errorf("%s: same token as %s; both skipped", name, other))
			out = dropDigest(out, d)
			continue
		}
		seen[d] = name
		out = append(out, tokenEntry{name: name, role: role, digest: d})
	}
	s.mu.Lock()
	s.entries = out
	s.mu.Unlock()
	if len(out) == 0 {
		return 0, errs, errors.New(s.dir + " holds no valid API tokens")
	}
	return len(out), errs, nil
}

func dropDigest(in []tokenEntry, d [sha256.Size]byte) []tokenEntry {
	out := in[:0]
	for _, e := range in {
		if e.digest != d {
			out = append(out, e)
		}
	}
	return out
}

// lookup finds the entry for a presented token. It compares the digest
// against every entry in constant time, without early exit.
func (s *tokenStore) lookup(tok string) (tokenEntry, bool) {
	d := sha256.Sum256([]byte(tok))
	return s.byDigest(d)
}

func (s *tokenStore) byDigest(d [sha256.Size]byte) (tokenEntry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var found tokenEntry
	ok := 0
	for _, e := range s.entries {
		if subtle.ConstantTimeCompare(d[:], e.digest[:]) == 1 {
			found = e
			ok = 1
		}
	}
	return found, ok == 1
}

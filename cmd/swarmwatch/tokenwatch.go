package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// tokenWatcher re-reads the shared token file and the per-source tokens
// directory and applies changes to the running receiver. It polls rather
// than using inotify: a mounted Kubernetes Secret updates by swapping its
// ..data symlink, which a content poll sees reliably without a new
// dependency, and the kubelet only syncs every minute or so anyway.
//
// A read error (a blank token, a vanished directory mid-swap) keeps the
// previous set in force; the receiver itself refuses a set without tokens,
// so a reload can never switch authentication off.
type tokenWatcher struct {
	Literal string // -token: fixed, never re-read
	File    string // -token-file, used when Literal is empty
	Dir     string // -tokens-dir
	Apply   func(token string, tokens map[string]string) error
	Log     *slog.Logger

	last    string // fingerprint of the applied set
	skipped string // the skipped-file errors last logged
}

func (w *tokenWatcher) enabled() bool { return (w.Literal == "" && w.File != "") || w.Dir != "" }

func (w *tokenWatcher) load() (string, map[string]string, error) {
	tok := w.Literal
	if tok != "" {
		if err := checkIngestToken("-token", tok); err != nil {
			return "", nil, err
		}
	}
	if tok == "" && w.File != "" {
		t, err := readTokenFile(w.File)
		if err != nil {
			return "", nil, err
		}
		if err := checkIngestToken(w.File, t); err != nil {
			return "", nil, err
		}
		tok = t
	}
	var tokens map[string]string
	if w.Dir != "" {
		m, errs, err := readTokensDir(w.Dir)
		if err != nil {
			return "", nil, err
		}
		var b strings.Builder
		for _, e := range errs {
			b.WriteString(e.Error() + "\n")
		}
		if b.String() != w.skipped && w.Log != nil {
			for _, e := range errs {
				w.Log.Warn("ingest tokens: file skipped; that source is refused until it is fixed", "err", e)
			}
		}
		w.skipped = b.String()
		tokens = m
	}
	return tok, tokens, nil
}

func fingerprint(tok string, tokens map[string]string) string {
	h := sha256.New()
	h.Write([]byte(tok))
	keys := make([]string, 0, len(tokens))
	for k := range tokens {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h.Write([]byte{0})
		h.Write([]byte(k))
		h.Write([]byte{1})
		h.Write([]byte(tokens[k]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Check reloads once and applies the set when it changed.
func (w *tokenWatcher) Check() (bool, error) {
	tok, tokens, err := w.load()
	if err != nil {
		return false, err
	}
	fp := fingerprint(tok, tokens)
	if fp == w.last {
		return false, nil
	}
	if err := w.Apply(tok, tokens); err != nil {
		return false, err
	}
	w.last = fp
	return true, nil
}

// Prime records the set loaded at startup as already applied.
func (w *tokenWatcher) Prime(tok string, tokens map[string]string) { w.last = fingerprint(tok, tokens) }

// Run polls every interval until ctx ends.
func (w *tokenWatcher) Run(ctx context.Context, every time.Duration) {
	if every <= 0 || !w.enabled() {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			changed, err := w.Check()
			switch {
			case err != nil:
				w.Log.Warn("ingest tokens: reload failed, previous tokens stay in force", "err", err)
			case changed:
				w.Log.Info("ingest tokens reloaded")
			}
		}
	}
}

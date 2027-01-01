// Command litellmgen refreshes the embedded price-table seed from LiteLLM's
// MIT-licensed model_prices_and_context_window.json at a pinned commit.
//
// It keeps only the price fields the cost engine reads, drops entries with
// no token price, and writes internal/cost/seed/litellm.json.gz plus
// litellm.meta.json (commit, commit date, upstream SHA-256). Run it through
// go generate in internal/cost after bumping the pinned commit:
//
//	go run ./litellmgen -commit <sha> -date <RFC3339 commit date> -out seed
//
// The build never downloads anything; the seed is committed.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

const rawURL = "https://raw.githubusercontent.com/BerriAI/litellm/%s/model_prices_and_context_window.json"

// keep lists the fields copied into the seed.
var keep = map[string]bool{
	"input_cost_per_token":                      true,
	"output_cost_per_token":                     true,
	"cache_read_input_token_cost":               true,
	"cache_creation_input_token_cost":           true,
	"output_cost_per_reasoning_token":           true,
	"cache_creation_input_token_cost_above_1hr": true,
	"litellm_provider":                          true,
	"mode":                                      true,
}

// tierKey matches long-context tier prices such as
// input_cost_per_token_above_200k_tokens (no batch/priority/flex suffix).
var tierKey = regexp.MustCompile(`^(input_cost_per_token|output_cost_per_token|cache_read_input_token_cost|cache_creation_input_token_cost)_above_[0-9]+k_tokens$`)

// Meta describes the seed's provenance.
type Meta struct {
	Source       string    `json:"source"`
	Commit       string    `json:"commit"`
	CommitDate   time.Time `json:"commit_date"`
	UpstreamSHA  string    `json:"upstream_sha256"`
	Models       int       `json:"models"`
	License      string    `json:"license"`
	GeneratedFor string    `json:"generated_for"`
}

func main() {
	commit := flag.String("commit", "", "LiteLLM commit to pin (required)")
	date := flag.String("date", "", "commit date, RFC 3339 (required)")
	out := flag.String("out", "seed", "output directory")
	in := flag.String("in", "", "read this local file instead of downloading (must be the pinned commit's content)")
	flag.Parse()
	if err := run(*commit, *date, *out, *in); err != nil {
		fmt.Fprintln(os.Stderr, "litellmgen:", err)
		os.Exit(1)
	}
}

func run(commit, date, out, in string) error {
	if commit == "" || date == "" {
		return errors.New("-commit and -date are required")
	}
	when, err := time.Parse(time.RFC3339, date)
	if err != nil {
		return fmt.Errorf("-date: %w", err)
	}
	src := fmt.Sprintf(rawURL, commit)
	var body []byte
	if in != "" {
		body, err = os.ReadFile(in)
	} else {
		body, err = fetch(src)
	}
	if err != nil {
		return err
	}
	var raw map[string]map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return fmt.Errorf("decode upstream: %w", err)
	}
	pruned := map[string]map[string]any{}
	for name, entry := range raw {
		if name == "sample_spec" {
			continue
		}
		_, hasIn := entry["input_cost_per_token"].(float64)
		_, hasOut := entry["output_cost_per_token"].(float64)
		if !hasIn && !hasOut {
			continue
		}
		e := map[string]any{}
		for k, v := range entry {
			if v == nil {
				continue
			}
			if keep[k] || tierKey.MatchString(k) {
				e[k] = v
			}
		}
		pruned[name] = e
	}
	names := make([]string, 0, len(pruned))
	for n := range pruned {
		names = append(names, n)
	}
	sort.Strings(names)
	// json.Marshal sorts map keys, so the output is deterministic.
	js, err := json.Marshal(pruned)
	if err != nil {
		return err
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	zw.ModTime = when // deterministic header
	if _, err := zw.Write(js); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	meta := Meta{
		Source: src, Commit: commit, CommitDate: when.UTC(), UpstreamSHA: hex.EncodeToString(sum[:]),
		Models: len(names), License: "MIT (BerriAI/litellm)", GeneratedFor: "swarmwatch internal/cost seed",
	}
	mj, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "litellm.json.gz"), gz.Bytes(), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "litellm.meta.json"), append(mj, '\n'), 0o644)
}

func fetch(url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

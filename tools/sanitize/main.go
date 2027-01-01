// Command sanitize scrubs raw 'swarmwatch record' captures so they can be
// committed under testdata/. See internal/sanitize for the rules.
//
//	go run ./tools/sanitize raw.jsonl > testdata/otlp/foo.jsonl
//
// Several input files may be given; ids are mapped consistently across them
// and the output is their concatenation.
//
// With -agy the inputs are Antigravity CLI (agy) --output-format
// stream-json transcripts instead (one event per line):
//
//	go run ./tools/sanitize -agy raw-stream.jsonl > testdata/agy/foo.stream.jsonl
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/sanitize"
)

func main() {
	agy := flag.Bool("agy", false, "inputs are agy stream-json transcripts, not OTLP captures")
	flag.Parse()
	if flag.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: sanitize [-agy] <capture.jsonl>... > out.jsonl")
		os.Exit(2)
	}
	s := sanitize.New()
	if *agy {
		w := bufio.NewWriter(os.Stdout)
		for _, p := range flag.Args() {
			if err := agyFile(s, p, w); err != nil {
				fmt.Fprintln(os.Stderr, "sanitize:", p+":", err)
				os.Exit(1)
			}
		}
		if err := w.Flush(); err != nil {
			fmt.Fprintln(os.Stderr, "sanitize:", err)
			os.Exit(1)
		}
		return
	}
	sink := sanitize.Sink{S: s, Next: ingest.NewRecorder(os.Stdout)}
	for _, p := range flag.Args() {
		if err := ingest.ReplayFile(context.Background(), p, sink); err != nil {
			fmt.Fprintln(os.Stderr, "sanitize:", p+":", err)
			os.Exit(1)
		}
	}
}

func agyFile(s *sanitize.Sanitizer, path string, w *bufio.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		if out := s.AgyStreamLine(sc.Bytes()); out != nil {
			if _, err := w.Write(append(out, '\n')); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

package ligus

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// A Source yields ligus.facts.v1 lines. Every source reads Ligus's own
// export, never Ligus's database:
//
//   - CommandSource runs `ligus facts export --jsonl --since <cursor>` on
//     the member device (or wherever the operator points it);
//   - FileSource reads a JSONL file the operator appends exports to;
//   - DirSource reads the *.jsonl files an operator mounts into a
//     directory (one export per file), in name order;
//   - ReaderSource reads a stream (stdin) once.
type Source interface {
	// Name keys the source's checkpoint.
	Name() string
	// Read calls line for each line after pos and returns where the next
	// read resumes (the facts cursor is the caller's: it is taken from the
	// export's own cursor line).
	Read(ctx context.Context, pos Position, line func([]byte) error) (Position, error)
}

// MaxFactLine bounds one line; a longer line fails the read.
const MaxFactLine = 1 << 20

func scanLines(r io.Reader, line func([]byte) error) (int64, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var n int64
	for {
		b, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Accumulate a long line up to the bound.
			buf := append([]byte(nil), b...)
			for errors.Is(err, bufio.ErrBufferFull) {
				if len(buf) > MaxFactLine {
					return n, fmt.Errorf("ligus facts: line longer than %d bytes", MaxFactLine)
				}
				b, err = br.ReadSlice('\n')
				buf = append(buf, b...)
			}
			b = buf
		}
		if len(b) > 0 && b[len(b)-1] == '\n' {
			n += int64(len(b))
			if t := bytes.TrimSpace(b); len(t) > 0 {
				if lerr := line(t); lerr != nil {
					return n, lerr
				}
			}
		} else if err == nil {
			continue
		}
		if err == io.EOF {
			// A partial last line (no newline yet) is left for the next read.
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// CommandSource runs the Ligus CLI's facts export.
type CommandSource struct {
	Bin  string   // the ligus binary (default "ligus" on PATH)
	Args []string // extra arguments before the subcommand, if any
	Env  []string // extra environment (e.g. LIGUS_DATA_DIR=…)
}

func (c *CommandSource) bin() string {
	if c.Bin == "" {
		return "ligus"
	}
	return c.Bin
}

// Name implements Source.
func (c *CommandSource) Name() string { return "cmd:" + c.bin() }

// Read implements Source.
func (c *CommandSource) Read(ctx context.Context, pos Position, line func([]byte) error) (Position, error) {
	since := pos.Cursor
	if since == "" {
		since = "0"
	}
	if !ValidCursor(since) {
		// Never pass a value the Ligus CLI could read as a flag.
		return pos, fmt.Errorf("ligus facts: refusing malformed cursor %q", truncate(since, 64))
	}
	args := append(append([]string(nil), c.Args...), "facts", "export", "--jsonl", "--since", since)
	cmd := exec.CommandContext(ctx, c.bin(), args...)
	cmd.Env = append(childEnv(os.Environ()), c.Env...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return pos, err
	}
	if err := cmd.Start(); err != nil {
		return pos, fmt.Errorf("run %s: %w", c.bin(), err)
	}
	_, rerr := scanLines(out, line)
	if rerr != nil {
		_ = cmd.Process.Kill()
	}
	werr := cmd.Wait()
	if rerr != nil {
		return pos, rerr
	}
	if werr != nil {
		return pos, fmt.Errorf("%s facts export: %w: %s", c.bin(), werr, strings.TrimSpace(stderr.String()))
	}
	return pos, nil
}

// childEnv is the environment the Ligus CLI runs with: the exporter's own,
// minus swarmwatch's settings and secrets (API and ingest tokens), which
// the Ligus CLI has no use for. LIGUS_* and the rest pass through.
func childEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "SWARMWATCH_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// sqliteMagic starts every SQLite database file.
const sqliteMagic = "SQLite format 3\x00"

// refuseDatabase fails for a SQLite database (such as Ligus's own): the
// reader takes facts exports only, never a database.
func refuseDatabase(f *os.File, name string) error {
	head := make([]byte, len(sqliteMagic))
	n, _ := f.ReadAt(head, 0)
	if string(head[:n]) == sqliteMagic {
		return fmt.Errorf("%s is a SQLite database, not a facts export: run `ligus facts export --jsonl` instead", name)
	}
	return nil
}

// FileSource reads a JSONL file from a byte offset: an operator appends
// exports to it. A file shorter than the offset was replaced and is read
// from the start.
type FileSource struct{ Path string }

// Name implements Source.
func (s *FileSource) Name() string { return "file:" + s.Path }

// Read implements Source.
func (s *FileSource) Read(ctx context.Context, pos Position, line func([]byte) error) (Position, error) {
	f, err := openSource(s.Path, false)
	if err != nil {
		return pos, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return pos, err
	}
	if !st.Mode().IsRegular() {
		return pos, fmt.Errorf("%s is not a regular file", s.Path)
	}
	if err := refuseDatabase(f, s.Path); err != nil {
		return pos, err
	}
	if st.Size() < pos.Offset {
		pos.Offset = 0
	}
	if pos.Offset > 0 && pos.Head != "" {
		// A file replaced by another (rotated, re-exported) at least as long
		// as the offset: its head differs, so read it from the start rather
		// than from the middle of a line.
		if h, err := fileHead(f, pos.Offset); err != nil {
			return pos, err
		} else if h != pos.Head {
			pos.Offset = 0
		}
	}
	if _, err := f.Seek(pos.Offset, io.SeekStart); err != nil {
		return pos, err
	}
	n, err := scanLines(f, line)
	if err != nil {
		return pos, err
	}
	pos.Offset += n
	pos.Head = ""
	if pos.Offset > 0 {
		if pos.Head, err = fileHead(f, pos.Offset); err != nil {
			return pos, err
		}
	}
	return pos, nil
}

// headLen bounds the bytes fileHead hashes.
const headLen = 4096

// fileHead fingerprints the first min(upTo, headLen) bytes of f: an
// appended file keeps its head, a replaced one doesn't.
func fileHead(f *os.File, upTo int64) (string, error) {
	k := min(upTo, headLen)
	b := make([]byte, k)
	if _, err := f.ReadAt(b, 0); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8]), nil
}

// DirSource reads the *.jsonl files of a directory, in name order, each
// once: name files so they sort in the order they were exported, and write
// each one completely before renaming it into place.
type DirSource struct{ Path string }

// Name implements Source.
func (s *DirSource) Name() string { return "dir:" + s.Path }

// Read implements Source.
func (s *DirSource) Read(ctx context.Context, pos Position, line func([]byte) error) (Position, error) {
	entries, err := os.ReadDir(s.Path) // not Glob: the path may hold [ or *
	if err != nil {
		return pos, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl") && e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if name <= pos.File {
			continue
		}
		if err := ctx.Err(); err != nil {
			return pos, err
		}
		// Opened without following a symlink swapped in since the listing,
		// and without blocking on a FIFO; then checked again on the handle.
		f, err := openSource(filepath.Join(s.Path, name), true)
		if err != nil {
			if isSkippable(err) {
				continue
			}
			return pos, err
		}
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			f.Close()
			continue
		}
		if err := refuseDatabase(f, name); err != nil {
			f.Close()
			return pos, err
		}
		_, err = scanLines(io.MultiReader(f, strings.NewReader("\n")), line)
		f.Close()
		if err != nil {
			return pos, fmt.Errorf("%s: %w", name, err)
		}
		pos.File = name
	}
	return pos, nil
}

// ReaderSource reads a stream (stdin) once.
type ReaderSource struct {
	R     io.Reader
	Label string
}

// Name implements Source.
func (s *ReaderSource) Name() string { return "stream:" + s.Label }

// Read implements Source.
func (s *ReaderSource) Read(ctx context.Context, pos Position, line func([]byte) error) (Position, error) {
	if s.R == nil {
		return pos, nil
	}
	_, err := scanLines(io.MultiReader(s.R, strings.NewReader("\n")), line)
	s.R = nil
	return pos, err
}

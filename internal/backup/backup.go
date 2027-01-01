// Package backup takes, lists, verifies, prunes and restores swarmwatch
// backups (docs/adr/0006-resilience.md).
//
// A backup is a directory swarmwatch-<UTC time>/ holding:
//
//	swarmwatch.db   a VACUUM INTO snapshot of the live database
//	salt            the identity-hash salt (hashes in the database are keyed by it)
//	manifest.json   time, binary version, schema versions, size and SHA-256
//
// It is written under a temporary name and renamed, so a directory with a
// manifest is complete. Backups hold the salt and every hashed identity:
// protect them like the data directory.
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// afterVerify is a test hook run before Restore copies the backup.
var afterVerify func()

// File names inside a backup.
const (
	DBFile       = "swarmwatch.db"
	SaltFile     = "salt"
	ManifestFile = "manifest.json"
	prefix       = "swarmwatch-"
	tmpPrefix    = ".tmp-"
	timeLayout   = "20060102T150405Z"
)

// Manifest describes one backup.
type Manifest struct {
	Format   int       `json:"format"`
	Created  time.Time `json:"created"`
	Version  string    `json:"version"`
	Schema   []int     `json:"schema_versions"`
	DBBytes  int64     `json:"db_bytes"`
	DBSHA256 string    `json:"db_sha256"`
}

// Entry is a complete backup found in a directory.
type Entry struct {
	Dir      string
	Manifest Manifest
}

// Create snapshots the database at dbPath and the salt into a new backup
// under outDir and returns its directory.
func Create(ctx context.Context, dbPath, salt, outDir, version string, now time.Time) (string, Manifest, error) {
	if salt == "" {
		return "", Manifest{}, errors.New("backup: no salt")
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return "", Manifest{}, err
	}
	name := prefix + now.UTC().Format(timeLayout)
	final := filepath.Join(outDir, name)
	if _, err := os.Stat(final); err == nil {
		return "", Manifest{}, fmt.Errorf("backup %s already exists", final)
	}
	tmp, err := os.MkdirTemp(outDir, tmpPrefix+name+"-")
	if err != nil {
		return "", Manifest{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(tmp)
		}
	}()
	db := filepath.Join(tmp, DBFile)
	if err := sqlite.Snapshot(ctx, dbPath, db); err != nil {
		return "", Manifest{}, err
	}
	if err := os.Chmod(db, 0o600); err != nil {
		return "", Manifest{}, err
	}
	sum, size, err := hashFile(db)
	if err != nil {
		return "", Manifest{}, err
	}
	if err := sqlite.CheckSaltAt(ctx, db, salt); err != nil {
		return "", Manifest{}, fmt.Errorf("backup: %w (wrong -salt-file?)", err)
	}
	schema, err := sqlite.SchemaVersions(ctx, db)
	if err != nil {
		return "", Manifest{}, err
	}
	m := Manifest{Format: 1, Created: now.UTC(), Version: version, Schema: schema, DBBytes: size, DBSHA256: sum}
	if err := writeFileSync(filepath.Join(tmp, SaltFile), []byte(salt+"\n")); err != nil {
		return "", Manifest{}, err
	}
	mb, _ := json.MarshalIndent(m, "", "  ")
	if err := writeFileSync(filepath.Join(tmp, ManifestFile), append(mb, '\n')); err != nil {
		return "", Manifest{}, err
	}
	if err := syncPath(db); err != nil {
		return "", Manifest{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		return "", Manifest{}, err
	}
	_ = syncPath(outDir)
	ok = true
	return final, m, nil
}

// List returns the complete backups in dir, newest first. Temporary and
// unreadable entries are skipped.
func List(dir string) ([]Entry, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, d := range des {
		if !d.IsDir() || !strings.HasPrefix(d.Name(), prefix) {
			continue
		}
		p := filepath.Join(dir, d.Name())
		m, err := readManifest(p)
		if err != nil {
			continue
		}
		out = append(out, Entry{Dir: p, Manifest: m})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.Created.After(out[j].Manifest.Created) })
	return out, nil
}

// Latest returns the newest complete backup in dir.
func Latest(dir string) (Entry, bool, error) {
	es, err := List(dir)
	if err != nil || len(es) == 0 {
		return Entry{}, false, err
	}
	return es[0], true, nil
}

// Prune keeps the newest keep backups in dir and removes the rest, plus
// temporary directories left by an interrupted backup.
func Prune(dir string, keep int) error {
	if keep < 1 {
		keep = 1
	}
	es, err := List(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range es[min(keep, len(es)):] {
		errs = append(errs, os.RemoveAll(e.Dir))
	}
	des, _ := os.ReadDir(dir)
	for _, d := range des {
		if d.IsDir() && strings.HasPrefix(d.Name(), tmpPrefix) {
			if fi, err := d.Info(); err == nil && time.Since(fi.ModTime()) > time.Hour {
				errs = append(errs, os.RemoveAll(filepath.Join(dir, d.Name())))
			}
		}
	}
	return errors.Join(errs...)
}

// Resolve turns a restore source into a backup directory: a backup itself
// (it has a manifest), or a directory of backups, whose newest is used.
func Resolve(from string) (string, error) {
	if _, err := os.Stat(filepath.Join(from, ManifestFile)); err == nil {
		return from, nil
	}
	e, ok, err := Latest(from)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%s: no backups", from)
	}
	return e.Dir, nil
}

// Verify checks a backup: the manifest, the database checksum, SQLite's
// full integrity check and the schema (CheckRestorable: the database is
// opened read-only as untrusted, on a private copy when a temporary
// directory is available), and that the salt is present and is the one the
// database was written with. Restore runs the same checks on the copy it
// installs.
func Verify(ctx context.Context, dir string) (Manifest, error) {
	m, err := readManifest(dir)
	if err != nil {
		return m, err
	}
	salt, err := readSalt(dir)
	if err != nil {
		return m, err
	}
	db := filepath.Join(dir, DBFile)
	if scratch, err := os.MkdirTemp("", "swarmwatch-verify-"); err == nil {
		defer os.RemoveAll(scratch)
		cp := filepath.Join(scratch, DBFile)
		if err := copyFile(db, cp); err != nil {
			return m, err
		}
		db = cp
	}
	if err := verifyDB(ctx, db, m, salt); err != nil {
		return m, fmt.Errorf("%s: %w", dir, err)
	}
	return m, nil
}

// verifyDB checks the database file p against the manifest and the salt.
func verifyDB(ctx context.Context, p string, m Manifest, salt string) error {
	sum, size, err := hashFile(p)
	if err != nil {
		return err
	}
	if sum != m.DBSHA256 || size != m.DBBytes {
		return errors.New("database checksum mismatch (backup damaged or changed); nothing was restored")
	}
	if err := sqlite.CheckRestorable(ctx, p); err != nil {
		return err
	}
	// The salt is not in the checksum: check it against the database.
	return sqlite.CheckSaltAt(ctx, p, salt)
}

// checkSaltTarget refuses a salt path that is a symlink (restore would
// replace the link, or, writing through it, the file it points to), or
// whose temporary name is anything but a stale regular file.
func checkSaltTarget(saltPath string) error {
	if fi, err := os.Lstat(saltPath); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("restore: %s is a symlink or not a regular file; refusing to replace it", saltPath)
	}
	if fi, err := os.Lstat(saltPath + ".tmp"); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("restore: %s.tmp is a symlink or not a regular file; refusing to write the salt", saltPath)
	}
	return nil
}

// Restore verifies the backup in dir and installs it as dbPath, with its
// salt as saltPath. The database is copied next to dbPath and the copy is
// what is verified (Verify's checks) and installed. Existing files are
// moved aside with a .pre-restore-<time> suffix (the database with its
// -wal and -shm), never deleted. A saltPath that is a symlink is refused.
// The caller must hold the data-directory lock.
func Restore(ctx context.Context, dir, dbPath, saltPath string, now time.Time) (aside []string, err error) {
	if saltPath != "" {
		if err := checkSaltTarget(saltPath); err != nil {
			return nil, err
		}
	}
	m, err := readManifest(dir)
	if err != nil {
		return nil, err
	}
	salt, err := readSalt(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, err
	}
	if afterVerify != nil {
		afterVerify()
	}
	tmp := dbPath + ".restore-tmp"
	_ = os.Remove(tmp) // a leftover (a symlink is removed, not followed)
	if err := copyFile(filepath.Join(dir, DBFile), tmp); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	// Verify the copy that is installed, not the backup: the backup may
	// change while it is read.
	if err := verifyDB(ctx, tmp, m, salt); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	suffix := ".pre-restore-" + now.UTC().Format(timeLayout)
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if _, err := os.Lstat(p); err == nil {
			if err := os.Rename(p, p+suffix); err != nil {
				return aside, err
			}
			aside = append(aside, p+suffix)
		}
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		return aside, err
	}
	if saltPath != "" {
		// Checked again: the target must not have become a symlink since.
		if err := checkSaltTarget(saltPath); err != nil {
			return aside, err
		}
		if old, err := os.ReadFile(saltPath); err == nil && strings.TrimSpace(string(old)) != salt {
			if err := os.Rename(saltPath, saltPath+suffix); err != nil {
				return aside, err
			}
			aside = append(aside, saltPath+suffix)
		}
		_ = os.Remove(saltPath + ".tmp") // a stale regular file (checkSaltTarget)
		if err := writeFileSync(saltPath+".tmp", []byte(salt+"\n")); err != nil {
			return aside, err
		}
		if err := os.Rename(saltPath+".tmp", saltPath); err != nil {
			return aside, err
		}
	}
	_ = syncPath(filepath.Dir(dbPath))
	return aside, nil
}

func readManifest(dir string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s: manifest: %w", dir, err)
	}
	if m.Format != 1 {
		return m, fmt.Errorf("%s: unknown backup format %d", dir, m.Format)
	}
	return m, nil
}

func readSalt(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, SaltFile))
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if len(s) < 16 {
		return "", fmt.Errorf("%s: salt missing or too short", dir)
	}
	return s, nil
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY|oNoFollow, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// writeFileSync creates p (it must not exist: never through a symlink, never
// over another file) with mode 0600 and fsyncs it.
func writeFileSync(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY|oNoFollow, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// syncPath fsyncs a file or directory (best effort for directories).
func syncPath(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

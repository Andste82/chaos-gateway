package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Migration upgrades the content of a file from one schema version to the next.
type Migration func(raw []byte) ([]byte, error)

// migrations maps a kind of file ("state", "revision", "status") and the version it upgrades
// from to the migration.
type migrations map[string]map[int]Migration

// defaultMigrations are the migrations of this build. Schema version 2 changes nothing in the files: it exists so that a build
// that reads only version 1 (v1.0.0) refuses the files of this one, with "schema version 2", instead of reading what it may
// not understand (plan D41, #179). Each step has a migration for each of the three kinds of file; when only the meaning of
// what a file may hold grows, it is bumpSchemaVersion, which changes the version and no other byte.
var defaultMigrations = migrations{
	"state":    {1: bumpSchemaVersion(1, 2)},
	"revision": {1: bumpSchemaVersion(1, 2)},
	"status":   {1: bumpSchemaVersion(1, 2)},
}

// bumpSchemaVersion is the migration of a step that changes nothing in the file but its version: it replaces the bytes of the
// top-level schema_version and keeps every other byte, so a revision's checksum, which is over the configuration's bytes,
// still holds.
func bumpSchemaVersion(from, to int) Migration {
	return func(raw []byte) ([]byte, error) { return setTopLevelInt(raw, "schema_version", int64(from), int64(to)) }
}

// setTopLevelInt replaces the integer value of a member of the top-level object of raw: the member must be there exactly
// once, with the value from. Only the bytes of that number change, the layout and every other byte stay; a member of the
// same name in a nested object (a configuration's own schema_version) is not touched.
func setTopLevelInt(raw []byte, key string, from, to int64) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object")
	}
	start, end := -1, -1
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, _ := tok.(string)
		afterKey := int(dec.InputOffset())
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if name != key {
			continue
		}
		if start >= 0 {
			return nil, fmt.Errorf("%s is there twice", key)
		}
		end = int(dec.InputOffset())
		// between the end of the key and the end of the value: white space, the colon, white space, the value
		start = afterKey + bytes.IndexByte(raw[afterKey:end], ':') + 1
		for start < end && isJSONSpace(raw[start]) {
			start++
		}
		n, err := strconv.ParseInt(string(raw[start:end]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s is %s, not an integer", key, raw[start:end])
		}
		if n != from {
			return nil, fmt.Errorf("%s is %d, not %d", key, n, from)
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, fmt.Errorf("the object does not end")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("there is more after the object")
	}
	if start < 0 {
		return nil, fmt.Errorf("there is no %s", key)
	}
	out := make([]byte, 0, len(raw)+4)
	out = append(out, raw[:start]...)
	out = strconv.AppendInt(out, to, 10)
	return append(out, raw[end:]...), nil
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// upgrade brings the content of a file to the current schema version, step by step. A file of a
// newer version is refused (ErrNewerSchema). The file on disk is not touched: migrateAll
// rewrites it, with a backup.
func (m migrations) upgrade(kind, path string, raw []byte) ([]byte, error) {
	for {
		v, err := schemaVersionOf(raw)
		if err != nil {
			return nil, &ErrCorrupt{path, err.Error()}
		}
		switch {
		case v == SchemaVersion:
			return raw, nil
		case v > SchemaVersion:
			return nil, &ErrNewerSchema{Path: path, Found: v, Supported: SchemaVersion}
		}
		step, ok := m[kind][v]
		if !ok {
			return nil, &ErrCorrupt{path, fmt.Sprintf("there is no migration from schema version %d", v)}
		}
		if raw, err = step(raw); err != nil {
			return nil, fmt.Errorf("store: migrate %s from schema version %d: %w", path, v, err)
		}
	}
}

func schemaVersionOf(raw []byte) (int, error) {
	var head struct {
		SchemaVersion *int `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return 0, err
	}
	if head.SchemaVersion == nil {
		return 0, fmt.Errorf("no schema_version")
	}
	return *head.SchemaVersion, nil
}

// migrateAll rewrites every file of an older schema at the current version. The old content stays next to it as
// <file>.bak-v<version> (plan §3.9: a backup of the previous revision), written before the file, so that every migrated file
// has its backup even after a crash; `chaosgw schema-restore` (RestoreBackup) puts the backups back for a downgrade. The
// revisions go first and the pointer last: while the pointer is at the old version the migration is not finished, and the
// next Open finishes it.
func (s *Store) migrateAll() error {
	type file struct{ path, kind string }
	var files []file
	ids, err := s.revisionIDs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		files = append(files, file{s.revPath(id), "revision"})
		if _, err := os.Stat(s.statusPath(id)); err == nil {
			files = append(files, file{s.statusPath(id), "status"})
		}
	}
	files = append(files, file{s.statePath(), "state"})
	if raw, err := os.ReadFile(s.statePath()); err == nil {
		if v, err := schemaVersionOf(raw); err == nil && v < SchemaVersion {
			if err := s.removeStaleBackups(v); err != nil {
				return err
			}
		}
	}
	for _, f := range files {
		raw, err := os.ReadFile(f.path)
		if err != nil {
			return err
		}
		v, err := schemaVersionOf(raw)
		if err != nil {
			continue // corrupt files are reported when they are read
		}
		if v > SchemaVersion {
			return &ErrNewerSchema{Path: f.path, Found: v, Supported: SchemaVersion}
		}
		if v == SchemaVersion {
			continue
		}
		migrated, err := s.mig.upgrade(f.kind, f.path, raw)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(backupPath(f.path, v), raw, 0o640); err != nil {
			return err
		}
		if err := writeFileAtomic(f.path, migrated, 0o640); err != nil {
			return err
		}
	}
	return nil
}

// backupPath is where a migration keeps the content a file had at schema version v.
func backupPath(path string, v int) string { return fmt.Sprintf("%s.bak-v%d", path, v) }

// removeStaleBackups deletes the backups of version v of revisions that no longer exist, before a migration from v writes
// new ones. They are left from an earlier upgrade that was gone back from (RestoreBackup): the older build pruned those
// revisions since, and a later restore must not bring them back, because the backups are the state at the upgrade. A backup
// written by this migration always has its file, also after a crash, so a resumed migration keeps it.
func (s *Store) removeStaleBackups(v int) error {
	dir := filepath.Join(s.dir, "revisions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	suffix := fmt.Sprintf(".bak-v%d", v)
	for _, e := range entries {
		main, ok := strings.CutSuffix(e.Name(), suffix)
		if !ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, main)); errors.Is(err, os.ErrNotExist) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// CheckSchema says whether this build can read the store in dir (plan §3.9, downgrade), without opening it: it takes no
// lock, so it runs next to a running API, and it writes nothing, not even a migration. It returns an *ErrNewerSchema for
// the first file (the pointer, a revision or a revision's status) written by a newer version, and an *ErrRestoreInterrupted
// when a `chaosgw schema-restore` did not finish. A store that does not exist yet is fine, and a file that does not parse is
// left to the start, which reports it. The update script runs it with the image it is about to install, before it stops the
// running gateway (deploy/update.sh).
func CheckSchema(dir string) error {
	if err := checkRestoreMarker(dir); err != nil {
		return err
	}
	return checkSchema(dir, SchemaVersion)
}

// checkSchema is CheckSchema of a build that reads schema versions up to supported. With an older version it is what the
// schema-check of an older release answers (TestABuildOfTheEarlierSchemaVersionRefusesAMigratedStore).
func checkSchema(dir string, supported int) error {
	var paths []string
	paths = append(paths, filepath.Join(dir, "config.json"))
	entries, err := os.ReadDir(filepath.Join(dir, "revisions"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			paths = append(paths, filepath.Join(dir, "revisions", e.Name()))
		}
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if v, err := schemaVersionOf(raw); err == nil && v > supported {
			return &ErrNewerSchema{Path: path, Found: v, Supported: supported}
		}
	}
	return nil
}

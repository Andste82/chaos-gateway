package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// These tests are the store's part of #179 (plan D41): the files of every earlier release are migrated to this build's schema
// version with a backup of each file, an older build refuses the migrated files, and `chaosgw schema-restore`
// (RestoreBackup) puts the backups back for a downgrade. The data of the releases is the one internal/api's upgrade tests
// open (internal/api/testdata/releases, written by the real code of each release).

// releaseStore is the store of a release's data: the directory of its revisions and the schema version its files have.
type releaseStore struct {
	release string
	dir     string // the original, never written to
	version int
}

func releaseStores(t *testing.T) []releaseStore {
	t.Helper()
	manifests, err := filepath.Glob(filepath.Join("..", "api", "testdata", "releases", "v*", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out []releaseStore
	for _, m := range manifests {
		raw, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		var head struct {
			Release            string `json:"release"`
			StoreSchemaVersion int    `json:"store_schema_version"`
		}
		if err := json.Unmarshal(raw, &head); err != nil || head.Release == "" || head.StoreSchemaVersion < 1 {
			t.Fatalf("%s: %v %+v", m, err, head)
		}
		out = append(out, releaseStore{head.Release, filepath.Join(filepath.Dir(m), "data", "revisions"), head.StoreSchemaVersion})
	}
	if len(out) == 0 {
		t.Fatal("there is no release data in ../api/testdata/releases")
	}
	return out
}

// copyStore copies the files of a store into a new directory of the test.
func copyStore(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "state")
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o750)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), raw, 0o640)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// storeFiles maps the files of a store (pointer, revisions, status files and backups; not the lock) to their content.
func storeFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if strings.HasPrefix(rel, "schema-restore-") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == ".lock" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mustOpen(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func versionOf(t *testing.T, raw string) int {
	t.Helper()
	v, err := schemaVersionOf([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The data of every earlier release opens with this build: each file of the pointer and of the revisions is rewritten at this
// build's schema version, its content as the release wrote it stays next to it as <file>.bak-v<old>, and a revision file
// differs from what the release wrote only in its version, so its checksum still holds.
func TestTheStoreOfEveryEarlierReleaseIsMigratedWithABackupOfEachFile(t *testing.T) {
	for _, rs := range releaseStores(t) {
		t.Run(rs.release, func(t *testing.T) {
			before := storeFiles(t, rs.dir)
			dir := copyStore(t, rs.dir)
			s := mustOpen(t, dir)
			after := storeFiles(t, dir)
			if rs.version == SchemaVersion {
				if !reflect.DeepEqual(after, before) {
					t.Error("a store of this build's schema version was changed by the open")
				}
				return
			}
			for rel, old := range before {
				if versionOf(t, old) != rs.version {
					t.Fatalf("%s is not at the release's schema version %d", rel, rs.version)
				}
				backup := fmt.Sprintf("%s.bak-v%d", rel, rs.version)
				if after[backup] != old {
					t.Errorf("%s: no backup with the content the release wrote", backup)
				}
				want, err := setTopLevelInt([]byte(old), "schema_version", int64(rs.version), SchemaVersion)
				if err != nil {
					t.Fatal(err)
				}
				if after[rel] != string(want) {
					t.Errorf("%s differs from what the release wrote in more than its schema version:\n%s", rel, after[rel])
				}
			}
			if len(after) != 2*len(before) {
				t.Errorf("%d files after the migration, want %d files and as many backups", len(after), len(before))
			}
			if bad, err := s.Verify(); err != nil || len(bad) != 0 {
				t.Errorf("Verify: %v %v", bad, err)
			}
			list, err := s.List(ListOptions{})
			if err != nil || len(list) == 0 {
				t.Fatalf("List: %v %v", list, err)
			}
			for _, r := range list {
				if r.SchemaVersion != 1 {
					t.Errorf("revision %d: the API's schema version is the configuration's, 1, not %d", r.Id, r.SchemaVersion)
				}
			}
		})
	}
}

// Schema version 2 changes nothing but the number at the top of each file: the configuration's own schema_version inside a
// revision stays, and so does every other byte.
func TestTheMigrationToSchemaVersion2ChangesNothingButTheVersion(t *testing.T) {
	revision := "{\n  \"schema_version\": 1,\n  \"id\": 3,\n  \"configuration\": {\n    \"schema_version\": 1,\n    \"x\": [1, {\"schema_version\": 1}]\n  }\n}\n"
	for _, kind := range []string{"state", "revision", "status"} {
		out, err := defaultMigrations[kind][1]([]byte(revision))
		want := strings.Replace(revision, `"schema_version": 1`, `"schema_version": 2`, 1)
		if err != nil || string(out) != want {
			t.Errorf("%s: %v\n%s", kind, err, out)
		}
	}
	compact := `{"next_id":9,"schema_version":1}`
	if out, err := bumpSchemaVersion(1, 2)([]byte(compact)); err != nil || string(out) != `{"next_id":9,"schema_version":2}` {
		t.Errorf("compact: %v %s", err, out)
	}
	for name, raw := range map[string]string{
		"no version":                     `{"id": 1, "configuration": {"schema_version": 1}}`,
		"another version":                `{"schema_version": 3}`,
		"a version twice":                `{"schema_version": 1, "schema_version": 1}`,
		"a version that is no integer":   `{"schema_version": "1"}`,
		"a fraction":                     `{"schema_version": 1.0}`,
		"no object":                      `[1]`,
		"something after the object":     `{"schema_version": 1} {}`,
		"an object that does not finish": `{"schema_version": 1,`,
	} {
		if out, err := bumpSchemaVersion(1, 2)([]byte(raw)); err == nil {
			t.Errorf("%s: migrated to %s", name, out)
		}
	}
}

// A crash in the middle of the migration leaves some files at the new version (each with its backup) and the rest, the
// pointer last, at the old one: the next open finishes it, and every backup still holds what the release wrote.
func TestAHalfMigratedStoreIsFinishedAtTheNextOpen(t *testing.T) {
	rs := releaseStores(t)[0]
	if rs.version == SchemaVersion {
		t.Skip("the oldest release data is at this build's schema version")
	}
	before := storeFiles(t, rs.dir)
	dir := copyStore(t, rs.dir)
	// what migrateAll did before the crash: the first half of the revision files, backup first
	var rels []string
	for rel := range before {
		if strings.HasPrefix(rel, "revisions/") {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	for _, rel := range rels[:len(rels)/2] {
		path := filepath.Join(dir, rel)
		if err := os.WriteFile(fmt.Sprintf("%s.bak-v%d", path, rs.version), []byte(before[rel]), 0o640); err != nil {
			t.Fatal(err)
		}
		setSchemaVersion(t, path, rs.version, SchemaVersion)
	}
	if err := checkSchema(dir, rs.version); err == nil {
		t.Fatal("the half-migrated store is readable by the release")
	}
	mustOpen(t, dir)
	after := storeFiles(t, dir)
	for rel, old := range before {
		if after[fmt.Sprintf("%s.bak-v%d", rel, rs.version)] != old {
			t.Errorf("%s: the backup does not hold what the release wrote", rel)
		}
		if v := versionOf(t, after[rel]); v != SchemaVersion {
			t.Errorf("%s is at schema version %d", rel, v)
		}
	}
}

// Once migrated, a store opens again without a new backup and without a change of any file.
func TestAMigratedStoreOpensAgainWithoutNewBackups(t *testing.T) {
	rs := releaseStores(t)[0]
	dir := copyStore(t, rs.dir)
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	first := storeFiles(t, dir)
	mustOpen(t, dir)
	if second := storeFiles(t, dir); !reflect.DeepEqual(second, first) {
		t.Error("the second open changed the store")
	}
}

// Every step up to this build's version has a migration for each kind of file: without one, a store of that version would not
// open.
func TestThereIsAMigrationOfEveryKindFromEveryEarlierSchemaVersion(t *testing.T) {
	for v := 1; v < SchemaVersion; v++ {
		for _, kind := range []string{"state", "revision", "status"} {
			if defaultMigrations[kind][v] == nil {
				t.Errorf("no migration of the %s from schema version %d", kind, v)
			}
		}
	}
	for kind, steps := range defaultMigrations {
		for v := range steps {
			if v < 1 || v >= SchemaVersion {
				t.Errorf("a migration of the %s from schema version %d, which is not an earlier version", kind, v)
			}
		}
	}
}

// What a build of the release's schema version says to the migrated store: the files need a newer version. This is what the
// schema check of the release's image answers when update.sh is asked to go back to it (exit 4), and the start of its API
// refuses the store the same way (tools/releasedata/check-downgrade.sh runs the real release's code on it).
func TestABuildOfTheEarlierSchemaVersionRefusesAMigratedStore(t *testing.T) {
	for _, rs := range releaseStores(t) {
		t.Run(rs.release, func(t *testing.T) {
			if rs.version == SchemaVersion {
				t.Skip("the release writes this build's schema version")
			}
			dir := copyStore(t, rs.dir)
			if err := checkSchema(dir, rs.version); err != nil {
				t.Fatalf("the release does not read its own data: %v", err)
			}
			mustOpen(t, dir)
			err := checkSchema(dir, rs.version)
			var newer *ErrNewerSchema
			if !errors.As(err, &newer) || newer.Found != SchemaVersion || newer.Supported != rs.version {
				t.Fatalf("err = %v", err)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("schema version %d", SchemaVersion)) {
				t.Errorf("the message does not name the version: %v", err)
			}
		})
	}
}

// The API's Revision.schema_version is the configuration's (it was 1 and stays 1); the version of the file is the store's.
func TestARevisionReportsTheSchemaVersionOfItsConfigurationNotOfItsFile(t *testing.T) {
	s, dir := openStore(t)
	r := create(t, s, exampleConfig(t), 0, "")
	raw, _ := os.ReadFile(revFile(dir, r.Id))
	if versionOf(t, string(raw)) != SchemaVersion {
		t.Fatalf("the file is not at schema version %d", SchemaVersion)
	}
	got, cfg, err := s.Get(r.Id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ListOptions{})
	if err != nil || len(list) != 1 {
		t.Fatalf("List: %v %v", list, err)
	}
	for name, v := range map[string]int{"Create": r.SchemaVersion, "Get": got.SchemaVersion, "List": list[0].SchemaVersion} {
		if v != int(cfg.SchemaVersion) || v != 1 {
			t.Errorf("%s: schema version %d, want the configuration's %d", name, v, cfg.SchemaVersion)
		}
	}
}

// One revision whose configuration is no configuration (its checksum holds) does not stop the list; it answers with the
// version the configuration does not name, 0, and reading it says that it is corrupt.
func TestAListWithOneRevisionWhoseConfigurationDoesNotDecodeStillAnswers(t *testing.T) {
	s, dir := storeWithTwo(t)
	raw, err := os.ReadFile(revFile(dir, 2))
	if err != nil {
		t.Fatal(err)
	}
	var f revisionFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f.Configuration = json.RawMessage(`["no configuration"]`)
	f.SHA256 = sha256Sum(f.Configuration)
	fixed, _ := json.Marshal(f)
	if err := os.WriteFile(revFile(dir, 2), fixed, 0o640); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ListOptions{})
	if err != nil || len(list) != 2 || list[0].Id != 2 || list[0].SchemaVersion != 0 || list[1].SchemaVersion != 1 {
		t.Fatalf("List: %+v %v", list, err)
	}
	if _, _, err := s.Get(2); asCorrupt(err) == nil {
		t.Errorf("Get: %v", err)
	}
}

// The fingerprint of the envelope sees a new field, a renamed JSON member, a changed type and a new status; the check of the
// stored schemas (tools/releasedata) compares it with the one of the last release.
func TestTheEnvelopeFingerprintChangesWithAFieldATagOrAStatus(t *testing.T) {
	type inner struct {
		At time.Time `json:"at"`
	}
	type base struct {
		A int    `json:"a"`
		P *inner `json:"p,omitempty"`
	}
	type newField struct {
		A int    `json:"a"`
		P *inner `json:"p,omitempty"`
		B string `json:"b"`
	}
	type newTag struct {
		A int    `json:"aa"`
		P *inner `json:"p,omitempty"`
	}
	type newType struct {
		A int64  `json:"a"`
		P *inner `json:"p,omitempty"`
	}
	type innerChanged struct {
		At time.Time `json:"at"`
		N  int       `json:"n"`
	}
	type newInner struct {
		A int           `json:"a"`
		P *innerChanged `json:"p,omitempty"`
	}
	statuses := []string{"x", "y"}
	fp := func(v any, st []string) string { return envelopeFingerprint([]reflect.Type{reflect.TypeOf(v)}, st) }
	want := fp(base{}, statuses)
	if !strings.HasPrefix(want, "sha256:") || len(want) != len("sha256:")+64 {
		t.Fatalf("fingerprint %q", want)
	}
	if fp(base{}, []string{"y", "x"}) != want {
		t.Error("the order of the statuses changed the fingerprint")
	}
	for name, got := range map[string]string{
		"a new field":         fp(newField{}, statuses),
		"a new JSON name":     fp(newTag{}, statuses),
		"another type":        fp(newType{}, statuses),
		"a change inside":     fp(newInner{}, statuses),
		"a new status":        fp(base{}, []string{"x", "y", "z"}),
		"a status less":       fp(base{}, []string{"x"}),
		"a type of the store": fp(state{}, statuses),
	} {
		if got == want {
			t.Errorf("%s does not change the fingerprint", name)
		}
	}
	first := EnvelopeFingerprint()
	if second := EnvelopeFingerprint(); second != first || !strings.HasPrefix(first, "sha256:") {
		t.Errorf("the fingerprint of the store's envelope is not stable: %s, then %s", first, second)
	}
}

// ---- the way back -----------------------------------------------------------------------------

// upgradedRelease is the store of the oldest release data after an upgrade and some use of this build: the store is migrated,
// one revision of the release had no status file at the upgrade (as a corrupt one would have), two revisions are made and
// committed, and revision 1 and the stale candidate are pruned. The store is closed.
type upgradedRelease struct {
	rs       releaseStore
	dir      string
	before   map[string]string // the files as the release wrote them
	noStatus string            // the status file that was missing at the upgrade
	made     []int64           // the revisions made after the upgrade
	pruned   []int64
}

func upgradeRelease(t *testing.T) upgradedRelease {
	t.Helper()
	rs := releaseStores(t)[0]
	if rs.version == SchemaVersion {
		t.Skip("the oldest release data is at this build's schema version")
	}
	u := upgradedRelease{rs: rs, dir: copyStore(t, rs.dir), noStatus: "revisions/000002.status.json"}
	if err := os.Remove(filepath.Join(u.dir, u.noStatus)); err != nil {
		t.Fatal(err)
	}
	u.before = storeFiles(t, u.dir)
	s, err := Open(u.dir)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, cfg, err := s.Active()
		if err != nil {
			t.Fatal(err)
		}
		r := create(t, s, changed(t, cfg), s.ActiveID(), "after the upgrade")
		if _, err := s.Commit(r.Id, t0); err != nil {
			t.Fatal(err)
		}
		u.made = append(u.made, r.Id)
	}
	ids, err := s.revisionIDs()
	if err != nil {
		t.Fatal(err)
	}
	if u.pruned, err = s.Prune(len(ids) - 1); err != nil || !slices.Contains(u.pruned, 1) {
		t.Fatalf("Prune: %v %v", u.pruned, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return u
}

// The backups bring back the store as the release left it at the upgrade: every revision and status file as it wrote them,
// the ones pruned since included; the revisions made since are moved aside with their status, not deleted; the pointer is the
// release's but for a next_id above every id that was handed out; the release's schema check reads it again. Opened by this
// build again (a second upgrade), it gives the next revision an id that was never used.
func TestRestoringTheBackupsBringsBackTheStoreAsItWasAtTheUpgrade(t *testing.T) {
	u := upgradeRelease(t)
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	rep, err := RestoreBackup(u.dir, RestoreOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSchema(u.dir, u.rs.version); err != nil {
		t.Fatalf("the release does not read the restored store: %v", err)
	}
	after := storeFiles(t, u.dir)
	var oldPointer struct {
		Active int64 `json:"active"`
		NextID int64 `json:"next_id"`
	}
	if err := json.Unmarshal([]byte(u.before["config.json"]), &oldPointer); err != nil {
		t.Fatal(err)
	}
	for rel, old := range u.before {
		if rel == "config.json" {
			continue
		}
		if after[rel] != old {
			t.Errorf("%s is not as the release wrote it", rel)
		}
	}
	if _, ok := after[u.noStatus]; ok {
		t.Errorf("%s did not exist at the upgrade and exists after the restore", u.noStatus)
	}
	for rel := range after {
		if !strings.Contains(rel, ".bak-v") && u.before[rel] == "" && rel != "config.json" {
			t.Errorf("%s was not there at the upgrade", rel)
		}
	}
	last := u.made[len(u.made)-1]
	wantPointer, err := setTopLevelInt([]byte(u.before["config.json"]), "next_id", oldPointer.NextID, last+1)
	if err != nil {
		t.Fatal(err)
	}
	if after["config.json"] != string(wantPointer) {
		t.Errorf("config.json:\n%s\nwant\n%s", after["config.json"], wantPointer)
	}
	moved := filepath.Join(u.dir, "schema-restore-20261224T180000Z")
	for _, id := range u.made {
		for _, name := range []string{revisionName(id) + ".json", revisionName(id) + ".status.json"} {
			if _, err := os.Stat(filepath.Join(moved, "revisions", name)); err != nil {
				t.Errorf("revision %d made after the upgrade is not kept: %v", id, err)
			}
		}
	}
	if rep.To != u.rs.version || rep.Active != oldPointer.Active || rep.NextID != last+1 || rep.MovedTo != moved ||
		!reflect.DeepEqual(rep.MovedRevisions, u.made) || len(rep.Moved) != 2*len(u.made) || rep.Unchanged {
		t.Errorf("report %+v", rep)
	}
	// the configurations schema-restore checks the WireGuard keys of: the active and the last known good revision as the
	// release wrote them
	var lkg struct {
		LastKnownGood int64 `json:"last_known_good"`
	}
	_ = json.Unmarshal([]byte(u.before["config.json"]), &lkg)
	if rep.LastKnownGood != lkg.LastKnownGood || lkg.LastKnownGood == 0 {
		t.Errorf("the report names %d as the last known good revision, the release had %d", rep.LastKnownGood, lkg.LastKnownGood)
	}
	for _, id := range []int64{oldPointer.Active, lkg.LastKnownGood} {
		var f struct {
			Configuration json.RawMessage `json:"configuration"`
		}
		if err := json.Unmarshal([]byte(u.before["revisions/"+revisionName(id)+".json"]), &f); err != nil {
			t.Fatal(err)
		}
		if got := rep.Configurations[id]; len(got) == 0 || string(got) != string(f.Configuration) {
			t.Errorf("the report's configuration of revision %d is not the release's:\n%s", id, got)
		}
	}
	for _, id := range u.pruned {
		if !slices.Contains(rep.Restored, "revisions/"+revisionName(id)+".json") {
			t.Errorf("the pruned revision %d is not among the restored files %v", id, rep.Restored)
		}
	}
	if _, err := os.Stat(filepath.Join(u.dir, restoreMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the marker is left: %v", err)
	}

	// a second upgrade: ids are never reused
	s := mustOpen(t, u.dir)
	if s.ActiveID() != oldPointer.Active {
		t.Errorf("active %d after the second upgrade, want %d", s.ActiveID(), oldPointer.Active)
	}
	_, cfg, err := s.Active()
	if err != nil {
		t.Fatal(err)
	}
	if r := create(t, s, changed(t, cfg), s.ActiveID(), ""); r.Id <= last {
		t.Errorf("the new revision got id %d, which revision %d had before the restore", r.Id, last)
	}
}

func TestRestoringIsRefusedWhileTheStoreIsOpen(t *testing.T) {
	u := upgradeRelease(t)
	s := mustOpen(t, u.dir)
	before := storeFiles(t, u.dir)
	if _, err := RestoreBackup(u.dir, RestoreOptions{Now: t0}); !errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v", err)
	}
	if !reflect.DeepEqual(storeFiles(t, u.dir), before) {
		t.Error("the refused restore changed the store")
	}
	_ = s
}

// A store this build made and never migrated has no state of an older version to go back to.
func TestRestoringIsRefusedWithoutABackupOfThePointer(t *testing.T) {
	d := dirWithTwo(t)
	before := storeFiles(t, d)
	for _, to := range []int{0, SchemaVersion - 1} {
		_, err := RestoreBackup(d, RestoreOptions{To: to, Now: t0})
		var nothing *ErrNothingToRestore
		if !errors.As(err, &nothing) || !strings.Contains(err.Error(), "never migrated") {
			t.Errorf("to %d: err = %v", to, err)
		}
	}
	if !reflect.DeepEqual(storeFiles(t, d), before) {
		t.Error("the refused restore changed the store")
	}
	if _, err := RestoreBackup(filepath.Join(t.TempDir(), "none"), RestoreOptions{Now: t0}); err == nil {
		t.Error("a directory without a store was restored")
	}
}

// A release's store whose pointer was lost is opened by this build: the pointer it rebuilds from the revisions is written at
// the release's version first, so the migration backs it up as the release's own, the stale backups of an earlier way back
// are removed as in every migration, and schema-restore goes back to the release with the revisions' backups. Written at this
// build's version, the pointer would have no backup and schema-restore would refuse the store ("never migrated").
func TestAPointerLostBeforeTheUpgradeIsRebuiltAtTheVersionOfTheRevisionsSoThatTheWayBackStaysOpen(t *testing.T) {
	rs := releaseStores(t)[0]
	if rs.version == SchemaVersion {
		t.Skip("the oldest release data is at this build's schema version")
	}
	dir := copyStore(t, rs.dir)
	var pointer struct {
		Active        int64 `json:"active"`
		LastKnownGood int64 `json:"last_known_good"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &pointer); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
	// a backup left from an earlier way back, of a revision the release pruned since
	stale := filepath.Join(dir, "revisions", revisionName(999)+".json"+fmt.Sprintf(".bak-v%d", rs.version))
	if err := os.WriteFile(stale, []byte("{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	s := mustOpen(t, dir)
	if s.ActiveID() != pointer.Active {
		t.Errorf("the rebuilt pointer names %d as active, the release had %d", s.ActiveID(), pointer.Active)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	files := storeFiles(t, dir)
	if v := versionOf(t, files["config.json"]); v != SchemaVersion {
		t.Errorf("the pointer is at version %d after the upgrade", v)
	}
	backup, ok := files[fmt.Sprintf("config.json.bak-v%d", rs.version)]
	if !ok {
		t.Fatalf("the rebuilt pointer has no backup of version %d: %v", rs.version, slices.Sorted(maps.Keys(files)))
	}
	if v := versionOf(t, backup); v != rs.version {
		t.Errorf("the backup of the rebuilt pointer is at version %d", v)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stale backup of an earlier way back is still there: %v", err)
	}
	rep, err := RestoreBackup(dir, RestoreOptions{Now: t0})
	if err != nil {
		t.Fatalf("schema-restore after the upgrade of a store whose pointer was lost: %v", err)
	}
	if rep.To != rs.version || rep.Active != pointer.Active {
		t.Errorf("report %+v", rep)
	}
	if err := checkSchema(dir, rs.version); err != nil {
		t.Errorf("the release does not read the restored store: %v", err)
	}
	// a new store has no older version to keep: its pointer is this build's
	fresh := filepath.Join(t.TempDir(), "state")
	n := mustOpen(t, fresh)
	_ = n.Close()
	if v := versionOf(t, storeFiles(t, fresh)["config.json"]); v != SchemaVersion {
		t.Errorf("the pointer of a new store is at version %d", v)
	}
}

// A restore that stopped in the middle (here: after the newer revisions were moved and half the files put back, with its
// marker) is finished by running it again, with the same result as a restore that ran through.
func TestRestoringAgainAfterACrashFinishesTheRestore(t *testing.T) {
	u := upgradeRelease(t)
	clean := copyStore(t, u.dir)
	if _, err := RestoreBackup(clean, RestoreOptions{Now: t0}); err != nil {
		t.Fatal(err)
	}

	plan, err := RestoreBackup(u.dir, RestoreOptions{Now: t0, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	stamp := t0.Format("20060102T150405Z")
	if err := os.WriteFile(filepath.Join(u.dir, restoreMarker), fmt.Appendf(nil, `{"to":%d,"stamp":%q}`, plan.To, stamp), 0o640); err != nil {
		t.Fatal(err)
	}
	for _, rel := range plan.Moved {
		dst := filepath.Join(u.dir, "schema-restore-"+stamp, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(u.dir, rel), dst); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range plan.Restored[:len(plan.Restored)/2] {
		raw, err := os.ReadFile(fmt.Sprintf("%s.bak-v%d", filepath.Join(u.dir, rel), plan.To))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(u.dir, rel), raw, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Open(u.dir); err == nil {
		t.Fatal("this build opened the half-restored store")
	}

	// a later run with another time keeps the directory of the interrupted one
	rep, err := RestoreBackup(u.dir, RestoreOptions{Now: t0.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if want := storeFiles(t, clean); !reflect.DeepEqual(storeFiles(t, u.dir), want) {
		t.Error("the finished restore differs from one that ran through")
	}
	if want := storeFiles(t, filepath.Join(clean, "schema-restore-"+stamp)); !reflect.DeepEqual(storeFiles(t, filepath.Join(u.dir, "schema-restore-"+stamp)), want) {
		t.Error("the moved files differ from the ones of a restore that ran through")
	}
	if rep.MovedTo != filepath.Join(u.dir, "schema-restore-"+stamp) || rep.NextID != plan.NextID {
		t.Errorf("report %+v, the plan was %+v", rep, plan)
	}
	if _, err := os.Stat(filepath.Join(u.dir, restoreMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the marker is left: %v", err)
	}
}

// While the marker of an interrupted restore is there, this build neither opens the store (it would migrate the half-restored
// store again) nor tells update.sh that it reads it.
func TestThisBuildRefusesToOpenAStoreWhoseRestoreWasInterrupted(t *testing.T) {
	dir := dirWithTwo(t)
	if err := os.WriteFile(filepath.Join(dir, restoreMarker), []byte(`{"to":1,"stamp":"20261202T000000Z"}`), 0o640); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{"Open": func() error { _, err := Open(dir); return err }(), "CheckSchema": CheckSchema(dir)} {
		var interrupted *ErrRestoreInterrupted
		if !errors.As(err, &interrupted) || !strings.Contains(err.Error(), "chaosgw schema-restore") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Without a version the restore goes back to the version of the last upgrade, the newest the pointer has a backup of.
func TestRestoringWithoutToGoesBackToTheLastUpgrade(t *testing.T) {
	u := upgradeRelease(t)
	rep, err := RestoreBackup(u.dir, RestoreOptions{Now: t0})
	if err != nil || rep.To != u.rs.version {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, err := os.Stat(filepath.Join(u.dir, fmt.Sprintf("config.json.bak-v%d", u.rs.version))); err != nil {
		t.Errorf("the backups must stay: %v", err)
	}
}

// A store that is at the version already (a restore that is done, or the release's own data) is left as it is.
func TestRestoringAStoreAtThatVersionChangesNothing(t *testing.T) {
	u := upgradeRelease(t)
	if _, err := RestoreBackup(u.dir, RestoreOptions{Now: t0}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{u.dir, copyStore(t, u.rs.dir)} {
		before := storeFiles(t, dir)
		rep, err := RestoreBackup(dir, RestoreOptions{Now: t0.Add(time.Hour)})
		if err != nil || !rep.Unchanged || len(rep.Restored) != 0 || len(rep.Moved) != 0 {
			t.Errorf("%s: %+v %v", dir, rep, err)
		}
		if !reflect.DeepEqual(storeFiles(t, dir), before) {
			t.Errorf("%s: the store was changed", dir)
		}
		if _, err := os.Stat(filepath.Join(dir, "schema-restore-"+t0.Add(time.Hour).Format("20060102T150405Z"))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: a directory for moved files was made: %v", dir, err)
		}
	}
}

// The backups stay after a restore, and the older build prunes revisions without knowing them. Running the restore again
// after the older build ran (a retry of `schema-restore` and the update to the older release) changes nothing: the
// revisions the older build pruned since stay gone, and the dry run says that there is nothing to restore.
func TestRestoringAgainAfterTheOlderBuildPrunedRevisionsDoesNotBringThemBack(t *testing.T) {
	u := upgradeRelease(t)
	first, err := RestoreBackup(u.dir, RestoreOptions{Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	// the older build prunes the revisions the restore put back (their backups are left)
	var pruned []string
	for _, rel := range first.Restored {
		if id, ok := revisionIDOf(rel); ok && id != first.Active && id != first.LastKnownGood {
			if err := os.Remove(filepath.Join(u.dir, rel)); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(fmt.Sprintf("%s.bak-v%d", filepath.Join(u.dir, rel), first.To)); err != nil {
				t.Fatalf("the backup of %s: %v", rel, err)
			}
			pruned = append(pruned, rel)
		}
	}
	if len(pruned) == 0 {
		t.Fatalf("the restore put back no revision besides the active and the last known good one: %+v", first)
	}
	before := storeFiles(t, u.dir)
	plan, err := RestoreBackup(u.dir, RestoreOptions{Now: t0.Add(time.Hour), DryRun: true})
	if err != nil || !plan.Unchanged || len(plan.Restored) != 0 || len(plan.Moved) != 0 {
		t.Errorf("the dry run of a second restore: %+v %v (the older build pruned %v)", plan, err, pruned)
	}
	rep, err := RestoreBackup(u.dir, RestoreOptions{Now: t0.Add(time.Hour)})
	if err != nil || !rep.Unchanged || len(rep.Restored) != 0 {
		t.Errorf("a second restore: %+v %v", rep, err)
	}
	if !reflect.DeepEqual(storeFiles(t, u.dir), before) {
		t.Errorf("a second restore changed the store; the older build had pruned %v", pruned)
	}
}

// A migration interrupted before its pointer (which it writes last) leaves the pointer at the older version and some files
// at the newer one, with their backups: a restore puts those back, although the pointer says the store is at that version.
func TestRestoringAStoreWhoseMigrationWasInterruptedPutsBackItsNewerFiles(t *testing.T) {
	rs := releaseStores(t)[0]
	if rs.version == SchemaVersion {
		t.Skip("the oldest release data is at this build's schema version")
	}
	dir := copyStore(t, rs.dir)
	before := storeFiles(t, dir)
	s := mustOpen(t, dir)
	_ = s.Close()
	// as if the migration had stopped before the pointer: the pointer as the release wrote it
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(before["config.json"]), 0o640); err != nil {
		t.Fatal(err)
	}
	rep, err := RestoreBackup(dir, RestoreOptions{Now: t0})
	if err != nil || len(rep.Restored) == 0 || rep.Unchanged {
		t.Fatalf("%+v %v", rep, err)
	}
	after := storeFiles(t, dir)
	for rel, raw := range before {
		if after[rel] != raw {
			t.Errorf("%s is not as the release wrote it", rel)
		}
	}
}

// A dry run says what a restore would do and changes nothing.
func TestARestoreDryRunChangesNothing(t *testing.T) {
	u := upgradeRelease(t)
	before := storeFiles(t, u.dir)
	rep, err := RestoreBackup(u.dir, RestoreOptions{Now: t0, DryRun: true})
	if err != nil || len(rep.Restored) == 0 || len(rep.MovedRevisions) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	if !reflect.DeepEqual(storeFiles(t, u.dir), before) {
		t.Error("the dry run changed the store")
	}
	if entries, _ := filepath.Glob(filepath.Join(u.dir, "schema-restore*")); len(entries) != 0 {
		t.Errorf("the dry run made %v", entries)
	}
}

func TestRestoringToTheCurrentOrANewerVersionIsAUsageError(t *testing.T) {
	u := upgradeRelease(t)
	before := storeFiles(t, u.dir)
	for _, to := range []int{-1, SchemaVersion, SchemaVersion + 1} {
		if _, err := RestoreBackup(u.dir, RestoreOptions{To: to, Now: t0}); err == nil || !strings.Contains(err.Error(), "goes back to an older one") {
			t.Errorf("to %d: %v", to, err)
		}
	}
	if !reflect.DeepEqual(storeFiles(t, u.dir), before) {
		t.Error("the refused restore changed the store")
	}
}

// After a way back, the older build prunes a revision whose backup is left from the first upgrade. The next upgrade removes that
// backup, so that a later restore brings back the state at that upgrade and not a revision the older build had deleted.
func TestABackupLeftFromAnEarlierUpgradeDoesNotBringBackARevisionPrunedSince(t *testing.T) {
	u := upgradeRelease(t)
	if _, err := RestoreBackup(u.dir, RestoreOptions{Now: t0}); err != nil {
		t.Fatal(err)
	}
	// the older build prunes revision 3 (it does not know the backups)
	for _, name := range []string{"000003.json", "000003.status.json"} {
		if err := os.Remove(filepath.Join(u.dir, "revisions", name)); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(u.dir) // the second upgrade
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	for _, name := range []string{"000003.json", "000003.status.json"} {
		if _, err := os.Stat(filepath.Join(u.dir, "revisions", fmt.Sprintf("%s.bak-v%d", name, u.rs.version))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the backup of the pruned %s is left: %v", name, err)
		}
	}
	if _, err := RestoreBackup(u.dir, RestoreOptions{Now: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(u.dir, "revisions", "000003.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the restore brought back a revision the older build had pruned: %v", err)
	}
}

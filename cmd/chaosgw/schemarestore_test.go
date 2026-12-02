package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/store"
)

// releaseStateDir copies the revisions of the oldest release data (internal/api/testdata/releases, written by the real code
// of that release) into a directory of the test.
func releaseStateDir(t *testing.T) string {
	t.Helper()
	src := filepath.Join("..", "..", "internal", "api", "testdata", "releases", "v1.0.0", "data", "revisions")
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

// upgradedStateDir is the release's store after this version started on it (the migration) and made one revision.
func upgradedStateDir(t *testing.T) (dir string, made int64) {
	t.Helper()
	dir = releaseStateDir(t)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_, cfg, err := st.Active()
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Create(cfg, store.CreateOptions{IfMatch: st.ActiveID(), Message: "after the update", By: model.Actor{Type: "user", Id: "admin"}})
	if err != nil {
		t.Fatal(err)
	}
	return dir, r.Id
}

func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != ".lock" {
			raw, _ := os.ReadFile(path)
			out[path] = string(raw)
		}
		return err
	})
	return out
}

// The restore says what it put back, which revisions it moved aside and where, what is active and where the ids go on, and
// what to do next; the release's schema check reads the store again.
func TestSchemaRestoreGoesBackAndSaysWhatItMovedAside(t *testing.T) {
	dir, made := upgradedStateDir(t)
	if code, _, _ := runCmd("schema-check", "--state-dir", dir); code != 0 {
		t.Fatal("this build does not read the migrated store")
	}
	code, out, errOut := runCmd("schema-restore", "--state-dir", dir)
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, want := range []string{
		"restored ", " files of schema version 1 in " + dir,
		"the revisions made since (9) are kept in " + filepath.Join(dir, "schema-restore-"),
		"the active revision is 5; new revisions start at 10",
		"update.sh --version <that version> --no-wait", "docs/recovery.md",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if made != 9 {
		t.Errorf("the revision made after the update is %d, the output names 9", made)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil || !strings.Contains(string(raw), `"schema_version": 1`) || !strings.Contains(string(raw), `"next_id": 10`) {
		t.Errorf("config.json: %v\n%s", err, raw)
	}
	if _, err := os.Stat(filepath.Join(dir, "revisions", "000009.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the revision made after the update is still among the revisions: %v", err)
	}
	// once more: nothing to do
	if code, out, _ := runCmd("schema-restore", "--state-dir", dir); code != 0 || !strings.Contains(out, "at schema version 1 already: nothing to restore") {
		t.Errorf("a second run: code %d, stdout %q", code, out)
	}
}

func TestSchemaRestoreDryRunChangesNothing(t *testing.T) {
	dir, _ := upgradedStateDir(t)
	before := stateFiles(t, dir)
	code, out, errOut := runCmd("schema-restore", "--state-dir", dir, "--dry-run")
	if code != 0 || !strings.Contains(out, "would restore ") || !strings.Contains(out, "(9) would be moved to ") || !strings.Contains(out, "dry run: nothing was changed") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if strings.Contains(out, "update.sh") {
		t.Errorf("a dry run tells to install the old release:\n%s", out)
	}
	if !reflect.DeepEqual(stateFiles(t, dir), before) {
		t.Error("the dry run changed the directory")
	}
}

// With the API running (it holds the store's lock) the restore refuses and says to stop it first.
func TestSchemaRestoreRefusesARunningGateway(t *testing.T) {
	dir, _ := upgradedStateDir(t)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	before := stateFiles(t, dir)
	code, out, errOut := runCmd("schema-restore", "--state-dir", dir)
	if code != 1 || out != "" || !strings.Contains(errOut, "the gateway is running; stop its API first (docker compose stop api)") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !reflect.DeepEqual(stateFiles(t, dir), before) {
		t.Error("the refused restore changed the directory")
	}
}

// A store this version made itself has no older state to go back to: refused with the way out.
func TestSchemaRestoreRefusesAConfigurationThatWasNeverMigrated(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	code, _, errOut := runCmd("schema-restore", "--state-dir", dir)
	if code != 1 || !strings.Contains(errOut, "never migrated") || !strings.Contains(errOut, "use a backup of the data directory") {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
}

func TestSchemaRestoreRejectsArgumentsItDoesNotKnow(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--to", "2"}, {"--to", "-1"}, {"--nope"}} {
		if code, _, errOut := runCmd(append([]string{"schema-restore"}, args...)...); code != 2 {
			t.Errorf("%v: code %d, stderr %q", args, code, errOut)
		}
	}
}

// releaseSecretsDir copies the WireGuard keys of the oldest release data into a directory of the test, with the modes the
// gateway gives them (the read-only store refuses a directory others can read).
func releaseSecretsDir(t *testing.T) string {
	t.Helper()
	src := filepath.Join("..", "..", "internal", "api", "testdata", "releases", "v1.0.0", "data", "secrets", "wireguard")
	dst := filepath.Join(t.TempDir(), "secrets")
	if err := os.MkdirAll(filepath.Join(dst, "wireguard"), 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, "wireguard", e.Name()), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// The restore puts back revisions, not keys: when this version deleted a key the restored active revision needs (a WireGuard
// network removed or a key rotated after the update, and committed), schema-restore names it, with --dry-run before anything
// changes too, and says what to do; when every key is there it says so; without the secrets directory it says it did not check.
func TestSchemaRestoreNamesTheWireGuardKeysTheRestoredRevisionsNoLongerHave(t *testing.T) {
	dir, _ := upgradedStateDir(t)
	sec := releaseSecretsDir(t)
	code, out, errOut := runCmd("schema-restore", "--state-dir", dir, "--secrets-dir", sec, "--dry-run")
	if code != 0 || !strings.Contains(out, "the WireGuard keys of the restored revisions are on this gateway") || strings.Contains(out, "warning") {
		t.Fatalf("every key there: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	// lab-hub's interface key, deleted as PruneKeeping deletes the key of a network that is gone
	const labHub = "4e2f9d1c-8b3a-4f6e-a1d7-2c9b8e7f6a54"
	if err := os.Remove(filepath.Join(sec, "wireguard", labHub+".json")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--dry-run"}, {}} {
		code, out, errOut := runCmd(append([]string{"schema-restore", "--state-dir", dir, "--secrets-dir", sec}, args...)...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
		for _, want := range []string{
			`warning: the active revision (5) names WireGuard keys this gateway no longer has: the interface key of WireGuard network "lab-hub"`,
			"put the secrets directory back from a backup made before the update", "docs/recovery.md",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: stdout lacks %q:\n%s", args, want, out)
			}
		}
		if strings.Contains(out, "are on this gateway") {
			t.Errorf("%v: says the keys are there:\n%s", args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(sec, "wireguard", labHub+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the check wrote a key")
	}

	// a key file that cannot be read: the keys of the revision were not checked, which is no all-clear
	sec3 := releaseSecretsDir(t)
	if err := os.WriteFile(filepath.Join(sec3, "wireguard", labHub+".json"), []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir3, _ := upgradedStateDir(t)
	code, out, errOut = runCmd("schema-restore", "--state-dir", dir3, "--secrets-dir", sec3, "--dry-run")
	if code != 0 || !strings.Contains(out, "the WireGuard keys of the active revision (5) were not checked") ||
		!strings.Contains(out, "warning: the WireGuard keys of a restored revision were not checked") || strings.Contains(out, "are on this gateway") {
		t.Errorf("a key that does not read: code %d, stdout %q, stderr %q", code, out, errOut)
	}

	dir2, _ := upgradedStateDir(t)
	code, out, _ = runCmd("schema-restore", "--state-dir", dir2, "--secrets-dir", filepath.Join(t.TempDir(), "none"))
	if code != 0 || !strings.Contains(out, "the WireGuard keys of the restored revisions were not checked") || !strings.Contains(out, ":ro") {
		t.Errorf("without the secrets: code %d\n%s", code, out)
	}
}

//go:build releasedata

// Built only with the tag releasedata, as tools/releasedata/check-downgrade.sh runs it with the chaosgw of the release: in a plain
// build it could only skip, and the testbed runners fail a run on any skip (CI run of PR #185).

package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/clock"
	"github.com/Andste82/chaos-gateway/internal/store"
)

// The way back from an upgrade (issue #179, plan D41): this build opens the data of the last release (the migration), is used
// with what is new since (a field of the configuration, a scenario with a time step and an NTP check, a token), and then
// `chaosgw schema-restore` (store.RestoreBackup) puts the backups back. The release's own chaosgw refuses the migrated store
// and reads the restored one. It needs that chaosgw: tools/releasedata/check-downgrade.sh builds it from the tag, runs this
// test, and then runs the release's own tests on what this test leaves (the old side, in tools/releasedata/<tag>/): the
// release's store.Open refuses the migrated store with ErrNewerSchema, and the release's gateway reopens the restored one with
// its revisions, tokens, password, CA, the run made here and the audit lines written here.
//
// What it leaves in $CHAOSGW_DOWNGRADE_OUT: migrated/ (the data after the upgrade, not restored), restored/ (the same after
// schema-restore) and after-upgrade.json (what the old side checks).
func TestTheDataOfTheLastReleaseGoesBackToItAfterAnUpgrade(t *testing.T) {
	oldChaosgw, release, out := os.Getenv("CHAOSGW_DOWNGRADE_OLD_CHAOSGW"), os.Getenv("CHAOSGW_DOWNGRADE_RELEASE"), os.Getenv("CHAOSGW_DOWNGRADE_OUT")
	if oldChaosgw == "" || release == "" || out == "" {
		t.Skip("needs the chaosgw of the release: tools/releasedata/check-downgrade.sh vX.Y.Z builds it and runs this test")
	}
	var s releaseSet
	for _, rs := range releaseSets(t) {
		if rs.name == release {
			s = rs
		}
	}
	if s.name == "" {
		t.Fatalf("there is no release data of %s in %s", release, releasesDir)
	}
	if s.m.StoreSchemaVersion >= store.SchemaVersion {
		t.Skipf("%s writes schema version %d, this build %d: there is no migration to go back from", release, s.m.StoreSchemaVersion, store.SchemaVersion)
	}
	for _, d := range []string{"migrated", "restored"} {
		if _, err := os.Stat(filepath.Join(out, d)); err == nil {
			t.Fatalf("%s exists: the downgrade check writes into a fresh directory", filepath.Join(out, d))
		}
	}

	// the real audit clock: the lines written here are of today, and the release's own audit log (real clock) keeps them.
	// The release's own lines expire with it a year after the data was written: then the log drops them at the open and
	// starts its ids again at 1, so the lines written here are told by what was there before, not by their ids
	g, root, clk := openReleaseSetWith(t, s, nil)
	before := auditIDsNow(t, g)
	iot := s.m.Networks["IoT"]
	if iot == "" {
		t.Fatal("the release data has no network IoT")
	}

	// a field that is new since the release, applied and confirmed
	domainRev := g.mustPatch(map[string]any{"networks": map[string]any{iot: map[string]any{"dns": map[string]any{"domain": "lab.test"}}}})
	a := g.apply(domainRev)
	if a.Status != 200 {
		t.Fatalf("applying the revision with dns.domain: %d %s", a.Status, a.Body)
	}
	if a.json(t)["status"] == "pending_confirm" {
		if c := g.do("POST", "/revisions/"+itoa(domainRev)+"/confirm", nil, nil, nil); c.Status != 200 {
			t.Fatalf("confirming %d: %d %s", domainRev, c.Status, c.Body)
		}
	}
	if st := g.do("GET", "/state", nil, nil, nil).json(t); st["active_revision"] != float64(domainRev) || st["safe_mode"] != false {
		t.Fatalf("the revision with dns.domain is not active: %v", st)
	}

	// a run of a scenario with a time step and an NTP check, which the release does not know; no device asks, so the check
	// fails and the run ends failed: what matters is that the record holds the step and the check
	run := g.postRun(timeScenario("after-the-upgrade",
		[]map[string]any{step("ahead", "0s", "time", map[string]any{"offset": "+1d"}), step("back", "2s", "remove", "ahead")},
		map[string]any{"ntp_queried": map[string]any{}, "window": map[string]any{"from": "ahead", "until": "back"}},
	), "")
	if run.Status != 201 {
		t.Fatalf("the time scenario: %d %s", run.Status, run.Body)
	}
	runID := run.json(t)["id"].(string)
	g.tickRun(clk, "the end of the time scenario", func() bool { st := g.run(runID)["status"]; return st != "running" && st != "queued" })
	runStatus := g.run(runID)["status"].(string)

	// a token made after the upgrade
	tr := g.do("POST", "/auth/tokens", map[string]any{"name": "rd-after-upgrade", "scope": "read"}, nil, nil)
	if tr.Status != 201 {
		t.Fatalf("POST /auth/tokens: %d %s", tr.Status, tr.Body)
	}
	token := tr.json(t)
	// the audit lines this build wrote
	auditIDs := auditLinesSince(t, g, before)
	if !slices.Contains(slices.Collect(maps.Values(auditIDs)), "token.create") || !slices.Contains(slices.Collect(maps.Values(auditIDs)), "run.create") {
		t.Fatalf("the audit lines written after the upgrade: %v", auditIDs)
	}
	apiClockEnd := clk.Now()
	g.close()

	// the upgrade as the release sees it: its schema check refuses the store, with the version
	copyTree(t, root, filepath.Join(out, "migrated"))
	state := filepath.Join(root, "revisions")
	if code, stdout, stderr := runOld(t, oldChaosgw, "schema-check", "--state-dir", state); code != 1 ||
		!strings.Contains(stderr, fmt.Sprintf("schema version %d", store.SchemaVersion)) {
		t.Fatalf("the schema check of %s on the migrated store: exit %d\n%s%s", release, code, stdout, stderr)
	}

	// the way back
	rep, err := store.RestoreBackup(state, store.RestoreOptions{Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if rep.To != s.m.StoreSchemaVersion || !slices.Contains(rep.MovedRevisions, domainRev) || rep.NextID <= domainRev || rep.Active != s.m.Revisions.Active {
		t.Fatalf("the restore: %+v (the revision with dns.domain is %d)", rep, domainRev)
	}
	if code, stdout, stderr := runOld(t, oldChaosgw, "schema-check", "--state-dir", state); code != 0 {
		t.Fatalf("the schema check of %s on the restored store: exit %d\n%s%s", release, code, stdout, stderr)
	}
	copyTree(t, root, filepath.Join(out, "restored"))
	after, _ := json.MarshalIndent(map[string]any{
		"release": release, "moved_revision": domainRev, "next_id": rep.NextID, "active": rep.Active,
		"token": map[string]any{"name": "rd-after-upgrade", "id": token["id"], "scope": "read", "value": token["token"]},
		"run":   map[string]any{"id": runID, "status": runStatus}, "audit_ids": auditIDs, "api_clock_end": apiClockEnd,
	}, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "after-upgrade.json"), append(after, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// auditIDsNow returns the ids of the audit lines the gateway serves (the newest page holds them all: the release data
// has fewer lines than a page).
func auditIDsNow(t *testing.T, g *gw) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for id := range auditLinesSince(t, g, nil) {
		ids[id] = true
	}
	return ids
}

// auditLinesSince returns the audit lines (id → action) the gateway serves that are not among before.
func auditLinesSince(t *testing.T, g *gw, before map[string]bool) map[string]string {
	t.Helper()
	r := g.do("GET", "/audit?limit=100", nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("GET /audit: %d %s", r.Status, r.Body)
	}
	items := r.json(t)["items"].([]any)
	if len(items) >= 100 {
		t.Fatalf("the audit log has a page of lines or more: read it page by page")
	}
	lines := map[string]string{}
	for _, it := range items {
		m := it.(map[string]any)
		if id := m["id"].(string); !before[id] {
			lines[id] = m["action"].(string)
		}
	}
	return lines
}

// The downgrade check runs every night on the newest release data, with the real audit clock. A year after the data was
// written the audit log drops every line of the release when it opens and its ids start again at 1, at or below the
// release's last id: the lines written after the upgrade must still be found (they are what the release's side checks).
func TestTheAuditLinesWrittenAfterAnUpgradeAreFoundWhenTheReleaseLinesHaveExpired(t *testing.T) {
	sets := releaseSets(t)
	s := sets[len(sets)-1]
	g, _, _ := openReleaseSetWith(t, s, clock.NewFake(s.m.GeneratedAt.AddDate(1, 0, 1)))
	before := auditIDsNow(t, g)
	if len(before) != 0 {
		t.Fatalf("a year and a day after the data was written the log still has the release's lines: %v", before)
	}
	if r := g.do("POST", "/auth/tokens", map[string]any{"name": "after-a-year", "scope": "read"}, nil, nil); r.Status != 201 {
		t.Fatalf("POST /auth/tokens: %d %s", r.Status, r.Body)
	}
	lines := auditLinesSince(t, g, before)
	if !slices.Contains(slices.Collect(maps.Values(lines)), "token.create") {
		t.Fatalf("the audit line of the token made after the upgrade is not found: %v", lines)
	}
	last, _ := strconv.Atoi(s.m.AuditLastID)
	for id := range lines {
		if n, _ := strconv.Atoi(id); n <= last {
			t.Logf("the line %s is at or below the release's last id %d: found by what was there before, not by its id", id, last)
		}
	}
}

// runOld runs the release's chaosgw.
func runOld(t *testing.T, bin string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, stdout.String(), stderr.String()
	case errors.As(err, &ee):
		return ee.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("%s: %v", bin, err)
	return -1, "", ""
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o700)
		case !d.Type().IsRegular():
			return nil // the sockets of the harness
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

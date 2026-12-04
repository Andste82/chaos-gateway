// Package ciconfig holds tests of the CI configuration itself: what the workflows check must follow what the
// image and the level 1 test lists say (P4-AUDIT-49).
package ciconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Andste82/chaos-gateway/internal/appliance"
)

func read(t *testing.T, rel ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, rel...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// apiDirs are the directories the image gives to the API's user (65532) for its named volumes.
func apiDirs(t *testing.T) []string {
	t.Helper()
	var dirs []string
	for _, l := range strings.Split(read(t, "deploy", "Dockerfile"), "\n") {
		if !strings.Contains(l, "chown 65532:65532 ") {
			continue
		}
		for _, f := range strings.Fields(l) {
			// the service namespace holder's directory is a tmpfs, not a named volume
			if (strings.HasPrefix(f, "/var/lib/chaosgw/") || strings.HasPrefix(f, "/run/chaosgw-kea-events")) && f != "/run/chaosgw-svcns" {
				dirs = append(dirs, f)
			}
		}
	}
	if len(dirs) < 6 {
		t.Fatalf("found only %v in the Dockerfile's chown line", dirs)
	}
	return dirs
}

// The fresh-volume check of CI (issue #57) must try every directory the image gives to the API's user. The capture
// volume was missing: a root-owned one would have failed every capture on a fresh host unnoticed.
func TestTheFreshVolumeCheckNamesEveryVolumeTheAPIWrites(t *testing.T) {
	ci := read(t, ".github", "workflows", "ci.yml")
	m := regexp.MustCompile(`(?m)^\s*for dir in (.*); do$`).FindStringSubmatch(ci)
	if m == nil {
		t.Fatal("ci.yml has no `for dir in ...; do` loop of the fresh-volume check")
	}
	loop := strings.Fields(m[1])
	have := map[string]bool{}
	for _, d := range loop {
		have[d] = true
	}
	for _, d := range apiDirs(t) {
		if !have[d] {
			t.Errorf("%s is writable for the API user in the image, but not in the fresh-volume loop of ci.yml (%v)", d, loop)
		}
	}
}

// The upgrade note of docs/install.md gives the same volumes to the API's user.
func TestTheUpgradeNoteChownsEveryVolumeTheAPIWrites(t *testing.T) {
	doc := read(t, "docs", "install.md")
	m := regexp.MustCompile(`(?m)^for v in (.*); do$`).FindStringSubmatch(doc)
	if m == nil {
		t.Fatal("docs/install.md has no `for v in ...; do` loop")
	}
	have := map[string]bool{}
	for _, v := range strings.Fields(m[1]) {
		have[v] = true
	}
	for _, d := range apiDirs(t) {
		if strings.HasPrefix(d, "/var/lib/chaosgw/") && !have[filepath.Base(d)] {
			t.Errorf("the volume %s is missing in the upgrade note's loop (%s)", filepath.Base(d), m[1])
		}
	}
}

// Every job that runs the testbed tests names the level 1 lists with -expect-pass, in the CI run and in the nightly
// kernel matrix: a test that skips on one kernel must not stay green.
func TestEveryTestbedRunNamesTheLevel1Lists(t *testing.T) {
	var lists []string
	for _, l := range strings.Split(read(t, ".github", "level1-tests.env"), "\n") {
		if m := regexp.MustCompile(`^([A-Z0-9_]+)=.+`).FindStringSubmatch(l); m != nil {
			lists = append(lists, m[1])
		}
	}
	if len(lists) < 7 {
		t.Fatalf("found only %v in .github/level1-tests.env", lists)
	}
	for _, w := range []struct {
		file string
		runs int
	}{{"ci.yml", 2}, {"nightly.yml", 1}} {
		text := read(t, ".github", "workflows", w.file)
		runs := 0
		for _, l := range strings.Split(text, "\n") {
			if !strings.Contains(l, "make test-vm") && !strings.Contains(l, "make test-privileged") {
				continue
			}
			if strings.Contains(l, "InTheBrowser") {
				continue // the browser job names its own three tests
			}
			runs++
			_, after, ok := strings.Cut(l, "-expect-pass ")
			if !ok {
				t.Errorf("%s: a testbed run without -expect-pass: %s", w.file, strings.TrimSpace(l))
				continue
			}
			for _, name := range lists {
				if !strings.Contains(after, "$"+name) {
					t.Errorf("%s: a testbed run does not pass $%s to -expect-pass", w.file, name)
				}
			}
		}
		if runs != w.runs {
			t.Errorf("%s: %d testbed runs found, want %d", w.file, runs, w.runs)
		}
		if !strings.Contains(text, `>> "$GITHUB_ENV"`) || !strings.Contains(text, "level1-tests.env") {
			t.Errorf("%s does not load .github/level1-tests.env into the environment of its jobs", w.file)
		}
	}
}

// The CI section of docs/development.md quotes the -expect-pass list of the testbed jobs; it names every list of
// .github/level1-tests.env, so that a maintainer who edits a workflow from the document drops none of them
// (P5-AUDIT-42: M22_LEVEL1 and M23_LEVEL1 were missing).
func TestTheDevelopmentGuideQuotesEveryLevel1List(t *testing.T) {
	var lists []string
	for _, l := range strings.Split(read(t, ".github", "level1-tests.env"), "\n") {
		if m := regexp.MustCompile(`^([A-Z0-9_]+)=.+`).FindStringSubmatch(l); m != nil {
			lists = append(lists, m[1])
		}
	}
	m := regexp.MustCompile("pass `-expect-pass ([^`]*)`").FindStringSubmatch(read(t, "docs", "development.md"))
	if m == nil {
		t.Fatal("docs/development.md quotes no `-expect-pass ...` list of the testbed jobs")
	}
	quoted := map[string]bool{}
	for _, v := range strings.Split(m[1], ",") {
		quoted[strings.TrimPrefix(v, "$")] = true
	}
	for _, name := range lists {
		if !quoted[name] {
			t.Errorf("docs/development.md quotes -expect-pass without $%s: %s", name, m[1])
		}
	}
	if len(quoted) != len(lists) {
		t.Errorf("docs/development.md quotes %d lists, .github/level1-tests.env has %d (%v)", len(quoted), len(lists), lists)
	}
}

// The interception proxy (M22) runs the same mitmproxy everywhere: in the image of the gateway, in the testbed image the level 1 tests run in and in the
// level 0 job that starts the real one for the tests of the responder. A version that differs in one of them would test something other than what ships.
func TestMitmproxyIsOneVersionInTheImageTheTestbedAndTheLevel0Job(t *testing.T) {
	want := map[string]string{}
	for file, re := range map[string]string{
		"deploy/Dockerfile":        `(?m)^ARG MITMPROXY_VERSION=(\S+)$`,
		".devcontainer/Dockerfile": `(?m)^ARG MITMPROXY_VERSION=(\S+)$`,
		".github/workflows/ci.yml": `pip" install -q mitmproxy==(\S+)`,
	} {
		m := regexp.MustCompile(re).FindStringSubmatch(read(t, strings.Split(file, "/")...))
		if m == nil {
			t.Errorf("%s names no mitmproxy version", file)
			continue
		}
		want[file] = m[1]
	}
	for file, v := range want {
		if v != want["deploy/Dockerfile"] {
			t.Errorf("%s has mitmproxy %s, the image has %s", file, v, want["deploy/Dockerfile"])
		}
	}
	// the level 0 job fails without mitmproxy instead of skipping the tests that need it
	if !strings.Contains(read(t, ".github", "workflows", "ci.yml"), "CHAOSGW_REQUIRE_MITMPROXY=1") {
		t.Error("the level 0 job does not require mitmproxy")
	}
}

// The tests that must run in the testbed jobs are all there: every test the list M22_LEVEL1 names exists in the Go sources, so a rename cannot leave
// a name in the list that no run can pass (the run would fail, which is the point; this says which name).
func TestEveryTestOfTheLevel1ListsExists(t *testing.T) {
	var sources []string
	root := filepath.Join("..", "..")
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, "_test.go") && !strings.Contains(p, "node_modules") {
			if b, err := os.ReadFile(p); err == nil {
				sources = append(sources, string(b))
			}
		}
		return nil
	})
	all := strings.Join(sources, "\n")
	for _, l := range strings.Split(read(t, ".github", "level1-tests.env"), "\n") {
		m := regexp.MustCompile(`^([A-Z0-9_]+)=(.+)`).FindStringSubmatch(l)
		if m == nil {
			continue
		}
		for _, name := range strings.Split(m[2], ",") {
			if !strings.Contains(all, "func "+name+"(t *testing.T)") {
				t.Errorf("%s names %s, which is no test", m[1], name)
			}
		}
	}
}

// The container of the interception proxy is started in CI (M22): the job builds the image, runs deploy/smoke-tlsproxy.sh with the tag it built, and the
// script starts the compose file of the proxy (not a copy of it) and uses the interpreter and the paths the Dockerfile and the compose file give it.
func TestTheInterceptionProxyContainerIsStartedByASmokeJob(t *testing.T) {
	ci := read(t, ".github", "workflows", "ci.yml")
	_, job, ok := strings.Cut(ci, "\n  tlsproxy-image:\n")
	if !ok {
		t.Fatal("ci.yml has no job tlsproxy-image")
	}
	if next := regexp.MustCompile(`\n  [a-z0-9-]+:\n`).FindStringIndex(job); next != nil {
		job = job[:next[0]]
	}
	for _, want := range []string{"file: deploy/Dockerfile", "load: true", "tags: chaos-gateway:ci", "deploy/smoke-tlsproxy.sh", "CHAOSGW_VERSION: ci"} {
		if !strings.Contains(job, want) {
			t.Errorf("the job tlsproxy-image lacks %q", want)
		}
	}
	script := read(t, "deploy", "smoke-tlsproxy.sh")
	compose := read(t, "deploy", "compose.tlsproxy.yaml")
	for _, want := range []string{"compose.tlsproxy.yaml", "9444", "/opt/chaosgw/tls-proxy/entry.py"} {
		if !strings.Contains(script, want) {
			t.Errorf("deploy/smoke-tlsproxy.sh does not mention %q", want)
		}
	}
	// the interpreter of the script is the virtualenv's, the one the Dockerfile makes and the compose file runs
	for name, text := range map[string]string{"the Dockerfile": read(t, "deploy", "Dockerfile"), "the compose file": compose} {
		if !strings.Contains(text, "/opt/chaosgw/tls-proxy/venv") {
			t.Errorf("%s does not name the virtualenv of the proxy", name)
		}
	}
	if !strings.Contains(script, "py=/opt/chaosgw/tls-proxy/venv/bin/python") {
		t.Error("the smoke script does not use the virtualenv's interpreter")
	}
	// the two directories the compose file mounts are the two the script gives it
	for _, dir := range []string{"/var/lib/chaosgw/service", "/var/lib/chaosgw/tlsca"} {
		if !strings.Contains(compose, dir) || !strings.Contains(script, dir) {
			t.Errorf("%s is not mounted by the compose file and replaced by the smoke script", dir)
		}
	}
	if fi, err := os.Stat(filepath.Join("..", "..", "deploy", "smoke-tlsproxy.sh")); err != nil || fi.Mode()&0o111 == 0 {
		t.Errorf("deploy/smoke-tlsproxy.sh is not executable: %v", err)
	}
}

// The examples of the documentation run in CI (M30): a job `docs` runs `make test-docs`, which runs the Go test that runs the
// `sh run` blocks of the documents, and the documents exist.
func TestTheCIRunsTheExamplesOfTheDocumentation(t *testing.T) {
	ci := read(t, ".github", "workflows", "ci.yml")
	i := strings.Index(ci, "\n  docs:\n")
	if i < 0 {
		t.Fatal("ci.yml has no job `docs`")
	}
	job := ci[i+1:]
	if j := strings.Index(job[1:], "\n  # "); j >= 0 {
		job = job[:j+1]
	}
	if !strings.Contains(job, "make test-docs") {
		t.Error("the job docs does not run `make test-docs`")
	}
	if mk := read(t, "Makefile"); !strings.Contains(mk, "test-docs:") || !strings.Contains(mk, "TestTheDocumentationExamplesRunAgainstTheGateway") {
		t.Error("the Makefile target test-docs does not run TestTheDocumentationExamplesRunAgainstTheGateway")
	}
	if src := read(t, "internal", "api", "docs_test.go"); !strings.Contains(src, "func TestTheDocumentationExamplesRunAgainstTheGateway(") {
		t.Error("internal/api/docs_test.go has no TestTheDocumentationExamplesRunAgainstTheGateway")
	}
	for _, doc := range []string{"user-guide.md", "api-guide.md", "cookbook.md", "troubleshooting.md", "recovery.md", "release-notes/v1.0.0.md", "release-notes/v1.1.0.md"} {
		if _, err := os.Stat(filepath.Join("..", "..", "docs", filepath.FromSlash(doc))); err != nil {
			t.Errorf("docs/%s: %v", doc, err)
		}
	}
	// the release workflow publishes the release notes of the tag instead of generated ones
	if img := read(t, ".github", "workflows", "image.yml"); !strings.Contains(img, "docs/release-notes/") {
		t.Error("image.yml does not use docs/release-notes/<tag>.md as the notes of the release")
	}
}

// The nightly job release-data runs the downgrade check of every release data with the release's own code (issue #179), not only
// of the newest, whose release may write the schema version of this build and have nothing to go back from: it needs the tags, so
// the checkout fetches the whole history, and a run that did not check fails.
func TestTheNightlyReleaseDataJobRunsTheDowngradeCheckWithTheTags(t *testing.T) {
	nightly := read(t, ".github", "workflows", "nightly.yml")
	i := strings.Index(nightly, "\n  release-data:\n")
	if i < 0 {
		t.Fatal("nightly.yml has no job release-data")
	}
	job := nightly[i+1:]
	if j := strings.Index(job[1:], "\n  # "); j >= 0 {
		job = job[:j+1]
	}
	for _, want := range []string{"fetch-depth: 0", "actions/setup-go", "tools/releasedata/check-downgrade.sh \"$tag\"", "internal/api/testdata/releases", "| sort -V)", "for tag in $tags; do"} {
		if !strings.Contains(job, want) {
			t.Errorf("the job release-data lacks %q:\n%s", want, job)
		}
	}
	if strings.Contains(job, "continue-on-error") || strings.Contains(job, "|| true") {
		t.Errorf("the job release-data does not fail when the check fails:\n%s", job)
	}
	script := read(t, "tools", "releasedata", "check-downgrade.sh")
	for _, want := range []string{"TestTheDataOfTheLastReleaseGoesBackToItAfterAnUpgrade", "TestTheMigratedStoreIsRefusedByThisRelease", "TestReopenTheReleaseDataAfterADowngrade", "--- PASS: "} {
		if !strings.Contains(script, want) {
			t.Errorf("check-downgrade.sh does not run or check %s", want)
		}
	}
}

// nightlyJob returns the text of a job of nightly.yml (up to the comment of the next job) and its steps.
func nightlyJob(t *testing.T, name string) (string, []workflowStep) {
	t.Helper()
	nightly := read(t, ".github", "workflows", "nightly.yml")
	i := strings.Index(nightly, "\n  "+name+":\n")
	if i < 0 {
		t.Fatalf("nightly.yml has no job %s", name)
	}
	job := nightly[i+1:]
	if j := strings.Index(job[1:], "\n  # "); j >= 0 {
		job = job[:j+1]
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(nightly), &wf); err != nil {
		t.Fatal(err)
	}
	return job, wf.Jobs[name].Steps
}

type workflowStep struct {
	ID   string            `yaml:"id"`
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	If   string            `yaml:"if"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]any    `yaml:"with"`
}

// `go test -timeout` of the level 2 upgrade test fits what it runs: the test runs the Ubuntu releases one after the other, each
// with up to appliance.UpgradeTestTimeout. `make test-appliance-upgrade` runs all of them (the test's default), a job of the
// nightly matrix one; a shorter timeout panics in the middle of a correct run and reports a test timeout.
func TestTheTimeoutsOfTheUpgradeTestFitTheUbuntuReleasesItRuns(t *testing.T) {
	timeout := func(where, text string) time.Duration {
		t.Helper()
		m := regexp.MustCompile(`-timeout ([0-9]+)m -v -run '\^TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts\$\$?'`).FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("%s runs no TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts with a -timeout in minutes", where)
		}
		n, _ := strconv.Atoi(m[1])
		return time.Duration(n) * time.Minute
	}
	_, target, ok := strings.Cut(read(t, "Makefile"), "\ntest-appliance-upgrade:")
	if !ok {
		t.Fatal("the Makefile has no target test-appliance-upgrade")
	}
	target, _, _ = strings.Cut(target, "\n\n")
	all := time.Duration(len(appliance.Releases)) * appliance.UpgradeTestTimeout
	if got := timeout("make test-appliance-upgrade", target); got < all+5*time.Minute {
		t.Errorf("make test-appliance-upgrade runs %d Ubuntu releases of up to %v each with -timeout %v", len(appliance.Releases), appliance.UpgradeTestTimeout, got)
	}
	job, _ := nightlyJob(t, "upgrade")
	if got := timeout("the nightly job upgrade", job); got < appliance.UpgradeTestTimeout+5*time.Minute {
		t.Errorf("the nightly job upgrade runs one Ubuntu release of up to %v with -timeout %v", appliance.UpgradeTestTimeout, got)
	}
}

// The nightly job upgrade runs the level 2 update from the previous published release (issue #179) with the image of the run, and a
// run that skipped or did not run the test fails: the test skips without its variables and leaves `go test` green.
func TestTheNightlyUpgradeJobRunsTheUpgradeTestAndFailsUnlessItPassed(t *testing.T) {
	job, steps := nightlyJob(t, "upgrade")
	for _, want := range []string{
		"timeout-minutes: 130", "fail-fast: false", "release: ['24.04', '26.04']", "udhcpc", "test -w /dev/kvm",
		"docker build -f deploy/Dockerfile -t chaos-gateway:appliance .", "set -o pipefail",
		"-run '^TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts$' ./internal/appliance",
		`grep -q -- "--- PASS: TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts "`, "::error title=Level 2 test did not pass::",
		"actions/upload-artifact",
	} {
		if !strings.Contains(job, want) {
			t.Errorf("the job upgrade lacks %q", want)
		}
	}
	if strings.Contains(job, "continue-on-error") || strings.Contains(job, "|| true") {
		t.Errorf("the job upgrade does not fail when the test fails:\n%s", job)
	}
	// the test gets the release the first step named, the image the job built and the release of the matrix
	var test *workflowStep
	for i := range steps {
		if strings.Contains(steps[i].Run, "TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts") {
			test = &steps[i]
		}
	}
	if test == nil {
		t.Fatal("no step of the job upgrade runs the upgrade test")
	}
	for name, want := range map[string]string{
		"CHAOSGW_APPLIANCE_PREVIOUS_VERSION": "${{ steps.previous.outputs.version }}",
		"CHAOSGW_APPLIANCE_IMAGE_TAR":        "${{ runner.temp }}/image.tar.gz",
		"CHAOSGW_APPLIANCE_RELEASES":         "${{ matrix.release }}",
	} {
		if test.Env[name] != want {
			t.Errorf("the step of the upgrade test sets %s to %q, want %q", name, test.Env[name], want)
		}
	}
	// the names the job uses are the test's
	src := read(t, "internal", "appliance", "upgrade_test.go")
	for _, want := range []string{"//go:build appliance", "func TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts(t *testing.T)", `os.Getenv("CHAOSGW_APPLIANCE_PREVIOUS_VERSION")`, `env("CHAOSGW_APPLIANCE_IMAGE_TAG", "chaos-gateway:appliance")`} {
		if !strings.Contains(src, want) {
			t.Errorf("internal/appliance/upgrade_test.go lacks %q", want)
		}
	}
}

// The job upgrade updates from the input previous_release, else the repository variable CHAOSGW_PREVIOUS_RELEASE, else the newest
// release before the commit under test, which tools/releasedata/previous-release.sh finds in the tags; so its checkout comes first and
// fetches them. Only without any release its second step says so with a notice and ends, and every later step is skipped: the notice
// branch is the only way the job ends green without the test.
func TestTheNightlyUpgradeJobFindsThePreviousReleaseAndSkipsWithANoticeOnlyWithoutOne(t *testing.T) {
	job, steps := nightlyJob(t, "upgrade")
	nightly := read(t, ".github", "workflows", "nightly.yml")
	if !regexp.MustCompile(`(?m)^      previous_release:\n        description: .*CHAOSGW_PREVIOUS_RELEASE.*previous-release\.sh`).MatchString(nightly) {
		t.Error("nightly.yml has no input previous_release of workflow_dispatch that names the variable CHAOSGW_PREVIOUS_RELEASE and the automatic default")
	}
	if len(steps) < 6 {
		t.Fatalf("the job upgrade has %d steps", len(steps))
	}
	checkout := steps[0]
	if !strings.HasPrefix(checkout.Uses, "actions/checkout@") || checkout.If != "" || fmt.Sprint(checkout.With["fetch-depth"]) != "0" {
		t.Errorf("the first step of the job upgrade is not a checkout of the whole history with its tags, for every run: %+v", checkout)
	}
	first := steps[1]
	if first.ID != "previous" || first.Env["PREVIOUS"] != "${{ inputs.previous_release || vars.CHAOSGW_PREVIOUS_RELEASE }}" {
		t.Errorf("the second step of the job upgrade does not name the previous release from the input or the variable: %+v", first)
	}
	auto := regexp.MustCompile(`(?s)if \[ -z "\$PREVIOUS" \]; then\s+PREVIOUS=\$\(sh tools/releasedata/previous-release\.sh\)\s+fi`)
	if !auto.MatchString(first.Run) {
		t.Errorf("the second step does not fall back to the newest release before the commit:\n%s", first.Run)
	}
	notice := regexp.MustCompile(`(?s)if \[ -z "\$PREVIOUS" \]; then\s+echo "::notice title=No previous release::[^"]*did not run"\s+echo "version=" >> "\$GITHUB_OUTPUT"\s+exit 0\s+fi`)
	if !notice.MatchString(first.Run) || auto.FindStringIndex(first.Run)[0] > notice.FindStringIndex(first.Run)[0] {
		t.Errorf("the second step has no notice branch after the fallback that ends it without a release:\n%s", first.Run)
	}
	if !strings.Contains(first.Run, `echo "version=$PREVIOUS" >> "$GITHUB_OUTPUT"`) || !strings.Contains(first.Run, "is not a version") {
		t.Errorf("the second step does not check the release and hand it on:\n%s", first.Run)
	}
	if n := strings.Count(job, "exit 0"); n != 1 {
		t.Errorf("the job upgrade has %d `exit 0`, want only the one of the notice branch", n)
	}
	for i, s := range steps[2:] {
		if !strings.Contains(s.If, "steps.previous.outputs.version != ''") {
			t.Errorf("step %d of the job upgrade (%s%s) runs without a previous release: if %q", i+3, s.Name, s.Uses, s.If)
		}
	}
}

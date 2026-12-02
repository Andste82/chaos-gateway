package main

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts that run a release's own code (generate.sh, check-downgrade.sh) replace the release data tests of the tag
// with the generator of the release. Those tests use each other (the downgrade test the reopen test's release sets), so
// one left behind breaks the build of internal/api in the worktree before the generator runs: rd_put_generator removes
// every releasedata*_test.go, and no other test file of internal/api may need what they declare. Run on this checkout,
// which is what the next tag holds.
func TestTheReleaseDataTestsLeaveTheWorktreeTogether(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	apiDir := filepath.Join(root, "internal", "api")
	work := t.TempDir()
	dst := filepath.Join(work, "src", "internal", "api")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	tests, err := filepath.Glob(filepath.Join(apiDir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range tests {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(p)), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	generator := filepath.Join(work, "generator_test.go")
	if err := os.WriteFile(generator, []byte("//go:build releasedata\n\npackage api_test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `set -eu; . "$1"; work=$2; repo=$3; rd_put_generator "$4"`, "sh",
		filepath.Join(root, "tools", "releasedata", "worktree.sh"), work, root, generator)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rd_put_generator: %v\n%s", err, out)
	}

	// what the release brought of its own release data tests: the names they declare
	removed, err := filepath.Glob(filepath.Join(apiDir, "releasedata*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) == 0 {
		t.Fatal("internal/api has no releasedata*_test.go: the test of the release data moved, and this test with it")
	}
	fset := token.NewFileSet()
	declared := map[string]string{}
	pkg := ""
	for _, p := range removed {
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		pkg = f.Name.Name
		for name, obj := range declaredNames(f) {
			declared[name] = filepath.Base(p) + " (" + obj + ")"
		}
		if _, err := os.Stat(filepath.Join(dst, filepath.Base(p))); err == nil {
			t.Errorf("rd_put_generator leaves %s in the worktree", filepath.Base(p))
		}
	}
	if declared["releaseSet"] == "" {
		t.Errorf("the release data tests declare no releaseSet, which the downgrade test uses: %v", declared)
	}
	for _, name := range []string{"zz_releasedata_test.go", "zz_releasedata_projection_test.go"} {
		if _, err := os.Stat(filepath.Join(dst, name)); err != nil {
			t.Errorf("rd_put_generator did not write %s: %v", name, err)
		}
	}

	// every test file the generator's build (-tags releasedata) compiles with it uses none of those names
	ctx := build.Default
	ctx.BuildTags = []string{"releasedata"}
	left, err := filepath.Glob(filepath.Join(dst, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range left {
		name := filepath.Base(p)
		if strings.HasPrefix(name, "zz_releasedata") {
			continue
		}
		if ok, err := ctx.MatchFile(dst, name); err != nil {
			t.Fatal(err)
		} else if !ok {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != pkg {
			continue
		}
		for _, id := range f.Unresolved {
			if from, ok := declared[id.Name]; ok {
				t.Errorf("internal/api/%s uses %s of %s, which rd_put_generator removes from the worktree of a release: name the file releasedata*_test.go, or give it a build tag", name, id.Name, from)
			}
		}
	}
}

// Both scripts take the old side of a release through rd_put_generator, not with a list of their own.
func TestTheScriptsOfTheReleaseDataPutTheGeneratorWithTheSharedHelper(t *testing.T) {
	for _, name := range []string{"generate.sh", "check-downgrade.sh"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		if !strings.Contains(s, `rd_put_generator "$generator"`) {
			t.Errorf("%s does not call rd_put_generator", name)
		}
		if strings.Contains(s, `"$work/src/internal/api/`) {
			t.Errorf("%s changes the worktree's internal/api itself: rd_put_generator does that", name)
		}
	}
}

// declaredNames returns the package-level names a file declares, with their kind.
func declaredNames(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				out[d.Name.Name] = "func"
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					out[spec.Name.Name] = "type"
				case *ast.ValueSpec:
					for _, n := range spec.Names {
						out[n.Name] = d.Tok.String()
					}
				}
			}
		}
	}
	return out
}

// previous-release.sh names the release the nightly upgrade test updates from: the newest release tag on the history of the commit
// under test, without pre-releases and without the commit's own tag (issue #179).
func TestThePreviousReleaseIsTheNewestReleaseBeforeTheCommitUnderTest(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "tools", "releasedata", "previous-release.sh")
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	previous := func(commit ...string) string {
		t.Helper()
		cmd := exec.Command("sh", append([]string{script}, commit...)...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("previous-release.sh %v: %v\n%s", commit, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(tags ...string) string {
		t.Helper()
		git("commit", "-q", "--allow-empty", "-m", "c")
		for _, tag := range tags {
			git("tag", tag)
		}
		return git("rev-parse", "HEAD")
	}
	git("init", "-q")
	commit()
	if got := previous(); got != "" {
		t.Errorf("without a release tag: %q, want nothing", got)
	}
	commit("v1.0.0-rc.1")
	v100 := commit("v1.0.0")
	commit("v1.1.0-rc.1", "not-a-release")
	if got := previous(); got != "1.0.0" {
		t.Errorf("after 1.0.0 with a release candidate on top: %q, want 1.0.0", got)
	}
	if got := previous(v100); got != "" {
		t.Errorf("on the commit of 1.0.0 itself: %q, want nothing (the only release is the commit under test)", got)
	}
	v110 := commit("v1.1.0")
	if got := previous(v110); got != "1.0.0" {
		t.Errorf("on the commit of 1.1.0: %q, want the release before it, 1.0.0", got)
	}
	commit("v1.10.0")
	commit()
	if got := previous(); got != "1.10.0" {
		t.Errorf("after 1.10.0: %q, want 1.10.0 (compared as versions, not as text)", got)
	}
}

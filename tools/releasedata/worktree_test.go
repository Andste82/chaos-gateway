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

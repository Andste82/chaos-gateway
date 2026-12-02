//go:build !testbed || browser

package api_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Built for the tests that run chaosctl as a program: the level 0 tests of the token dialog's lines (not built with the tag
// testbed, tokens_ctl_line_test.go) and the browser test of the testbed (e2e_ui_test.go).

// buildChaosctl builds the chaosctl binary, as examples_test.go does. Without VCS stamping: in the privileged container
// of the level 1 jobs the checkout belongs to another user, and git refuses its status (CI run of PR #176). Where Go has
// no cache it can write, it builds with one of the test's own.
func buildChaosctl(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "chaosctl")
	build := func(env ...string) ([]byte, error) {
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "../../cmd/chaosctl")
		cmd.Env = append(os.Environ(), env...)
		return cmd.CombinedOutput()
	}
	out, err := build()
	if err != nil && strings.Contains(string(out), "failed to initialize build cache") {
		out, err = build("GOCACHE=" + t.TempDir())
	}
	if err != nil {
		t.Fatalf("go build chaosctl: %v\n%s", err, out)
	}
	return bin
}

package api_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// #180: `chaosctl audit` against the API on the simulated kernel, run in-process like the other chaosctl tests
// (ctl_test.go), with the admin token of the harness (scope full) unless the test says otherwise.

func TestChaosctlPrintsTheAuditLogNewestFirstWithTheFiltersOfTheAPI(t *testing.T) {
	g := ready(t)
	id := g.mustPatch(map[string]any{"uplink": map[string]any{"gateway": "203.0.113.11"}})
	g.apply(id)
	if r := g.ctl("token", "create", "nightly", "--scope", "read"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	readToken := strings.TrimSuffix(g.ctl("token", "create", "dashboard", "--scope", "read").out, "\n")

	r := g.ctl("audit", "--action", "revision")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	lines := strings.Split(strings.TrimSuffix(r.out, "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "TIME") {
		t.Fatalf("a header and the three entries of the family revision: %q", r.out)
	}
	for i, want := range []string{"revision.apply", "revision.create", "revision.confirm"} {
		if f := strings.Fields(lines[i+1]); !strings.Contains(lines[i+1], " "+want+" ") || f[2] != "token" {
			t.Errorf("line %d: %q, want %s by a token", i+1, lines[i+1], want)
		}
	}
	if !strings.Contains(lines[1], "revision ") || !strings.Contains(lines[1], " api ") {
		t.Errorf("the apply names its object and the channel: %q", lines[1])
	}

	// --limit takes the newest; --json is the page of the API
	r = g.ctl("audit", "--limit", "2", "--json")
	var page struct {
		Items []struct {
			Action string `json:"action"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(r.out), &page); r.code != 0 || err != nil || len(page.Items) != 2 || page.Items[0].Action != "token.create" {
		t.Errorf("%+v %v", r, err)
	}
	if r := g.ctl("audit", "--since", "2999-01-01T00:00:00Z"); r.code != 0 || r.out != "" || !strings.Contains(r.err, "no entries") {
		t.Errorf("nothing in the future: %+v", r)
	}
	if r := g.ctl("audit", "--since", "1h", "--object", "token", "--all"); r.code != 0 || strings.Count(r.out, "token.create") != 2 {
		t.Errorf("the tokens of the last hour: %+v", r)
	}
	for _, args := range [][]string{{"--since", "yesterday"}, {"--object", ":x"}, {"--limit", "0"}, {"--limit", "3", "--all"}} {
		if r := g.ctl(append([]string{"audit"}, args...)...); r.code != 2 || r.err == "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	// the gateway refuses a token of the scope read, and chaosctl says so
	g.token = readToken
	if r := g.ctl("audit"); r.code != 2 || !strings.Contains(r.err, "full") {
		t.Errorf("with the scope read: %+v", r)
	}
}

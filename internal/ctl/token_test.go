package ctl

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// #169: --expires-in of `chaosctl token create` takes days alone or a Go duration, from one minute to 3650 days (the
// web app's upper bound). The days are checked before they are multiplied, so a huge count cannot wrap around int64
// into a valid-looking duration, and the result is whole seconds, so the request never carries µs or ns.
func TestTokenTTLAcceptsDaysAndGoDurationsWithinTheirBoundsAndRefusesTheRest(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"14d":    336 * time.Hour,
		"36h":    36 * time.Hour,
		"90m":    90 * time.Minute,
		"1h30m":  90 * time.Minute,
		"1m":     time.Minute,
		"3650d":  3650 * 24 * time.Hour,
		"87600h": 87600 * time.Hour,
		"1h0.5s": time.Hour + time.Second, // rounded to whole seconds
		"2m0.4s": 2 * time.Minute,
	} {
		got, err := parseTokenTTL(in)
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v; want %v", in, got, err, want)
		}
		if err == nil && got%time.Second != 0 {
			t.Errorf("%q: %v is not whole seconds", in, got)
		}
		if err == nil && strings.ContainsAny(got.String(), "µn") {
			t.Errorf("%q: %v would be sent with a unit below seconds", in, got)
		}
	}
	for in, msg := range map[string]string{
		"0d":                    "between 1m and 3650d",
		"-1h":                   "between 1m and 3650d",
		"1ms":                   "between 1m and 3650d",
		"59s":                   "between 1m and 3650d",
		"3651d":                 "between 1m and 3650d",
		"87601h":                "between 1m and 3650d",
		"200000d":               "between 1m and 3650d",
		"99999999999999999999d": "between 1m and 3650d",
		"soon":                  "days alone, like 14d, or a Go duration, like 36h",
		"1d12h":                 "days alone, like 14d, or a Go duration, like 36h",
		"14":                    "days alone, like 14d, or a Go duration, like 36h",
		"14w":                   "days alone, like 14d, or a Go duration, like 36h",
		"":                      "days alone, like 14d, or a Go duration, like 36h",
	} {
		got, err := parseTokenTTL(in)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: got %v, %v; want an error with %q", in, got, err, msg)
		}
	}
}

// #169: the value of a new token exists once, in the answer of the POST. `token create --out FILE` therefore makes
// the file before it asks: a path it cannot write creates no token at all. A write that fails after the token was
// made (here the gateway turns the path into a directory while it answers, so the rename fails) leaves a valid
// token nobody holds; chaosctl revokes it, and says how to when that fails too. The value is never printed instead.
func TestTokenCreateOutChecksTheFileBeforeTheTokenIsMadeAndRevokesATokenWhoseFileCannotBeFinished(t *testing.T) {
	const value = "cgw_ctlUnitValue0123456789abcdefghijkl"
	const id = "70000000-0000-4000-8000-000000000001"
	type gateway struct {
		mu        sync.Mutex
		log       []string
		onCreate  func()
		revokeErr bool
	}
	serve := func(t *testing.T, g *gateway, args ...string) (int, string, string) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			path := strings.TrimPrefix(r.URL.Path, "/api/v1")
			g.log = append(g.log, r.Method+" "+path)
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && path == "/auth/tokens":
				if g.onCreate != nil {
					g.onCreate()
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"id":%q,"name":"ci","scope":"full","created_at":"2026-12-01T12:00:00Z","token":%q}`, id, value)
			case r.Method == http.MethodDelete && path == "/auth/tokens/"+id && !g.revokeErr:
				w.WriteHeader(http.StatusNoContent)
			default:
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"type":"https://chaos-gateway.dev/problems/internal","title":"internal","status":500,"code":"internal","detail":"refused on purpose"}`)
			}
		}))
		defer srv.Close()
		var out, errb bytes.Buffer
		code := Run(args, Env{Stdout: &out, Stderr: &errb, Getenv: func(k string) string {
			return map[string]string{"CHAOSGW_URL": srv.URL, "CHAOSGW_TOKEN": "t"}[k]
		}})
		return code, out.String(), errb.String()
	}
	noValue := func(t *testing.T, outs ...string) {
		t.Helper()
		for _, s := range outs {
			if strings.Contains(s, "cgw_") {
				t.Errorf("the value is printed: %q", s)
			}
		}
	}

	t.Run("a path that cannot be written creates no token", func(t *testing.T) {
		g := &gateway{}
		file := filepath.Join(t.TempDir(), "missing", "ci.token")
		code, out, errb := serve(t, g, "token", "create", "ci", "--scope", "full", "--out", file)
		if code != ExitError || out != "" || !strings.Contains(errb, "--out: ") || !strings.Contains(errb, "no token was created") {
			t.Errorf("%d %q %q", code, out, errb)
		}
		if len(g.log) != 0 {
			t.Errorf("the gateway was asked: %v", g.log)
		}
	})

	t.Run("a file that cannot be finished revokes the token", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "ci.token")
		g := &gateway{onCreate: func() { _ = os.MkdirAll(filepath.Join(file, "in-the-way"), 0o700) }}
		code, out, errb := serve(t, g, "token", "create", "ci", "--scope", "full", "--out", file)
		if code != ExitError || out != "" || !strings.Contains(errb, "the value of token ci is lost, so the token was revoked") {
			t.Errorf("%d %q %q", code, out, errb)
		}
		if want := []string{"POST /auth/tokens", "DELETE /auth/tokens/" + id}; !reflect.DeepEqual(g.log, want) {
			t.Errorf("requests %v, want %v", g.log, want)
		}
		noValue(t, out, errb)
		if _, err := os.Stat(file + ".part"); err == nil {
			t.Error("a .part file with the value is left")
		}
	})

	t.Run("a revoke that fails too names the command that revokes it", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "ci.token")
		g := &gateway{revokeErr: true, onCreate: func() { _ = os.MkdirAll(filepath.Join(file, "in-the-way"), 0o700) }}
		code, out, errb := serve(t, g, "token", "create", "ci", "--scope", "full", "--out", file)
		if code != ExitError || out != "" || !strings.Contains(errb, "revoking it failed") || !strings.Contains(errb, "revoke it with 'chaosctl token revoke "+id+"'") {
			t.Errorf("%d %q %q", code, out, errb)
		}
		noValue(t, out, errb)
		if _, err := os.Stat(file + ".part"); err == nil {
			t.Error("a .part file with the value is left")
		}
	})
}

// #169: revoking only removes the credential. The overlays and runs the token made keep their owner, and the token
// can no longer `reset` them (it gets 401), so the help says that they stay and how the admin removes them; revoking a
// CI token to stop a job is a likely reason to revoke.
func TestTokenRevokeHelpSaysWhatTheTokenStartedKeepsGoingAndHowToRemoveIt(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Run([]string{"token", "revoke", "--help"}, Env{Stdout: &out, Stderr: &errb, Getenv: func(string) string { return "" }}); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	help := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{
		"every new request with it gets 401 at once",
		"What the token started keeps going",
		"the token can no longer reset them itself",
		`"chaosctl overlay delete"`,
		`"chaosctl abort"`,
		`"chaosctl reset --all", which removes every owner's overlays and runs`,
	} {
		if !strings.Contains(help, want) {
			t.Errorf("the help of token revoke does not say %q:\n%s", want, out.String())
		}
	}
}

// #169: the root help names the commands a token of scope overlays cannot run ('token list|create|revoke' joined
// them), and the chaosctl section of the development guide says the same in its own words. Every command the help
// lists as needing full is named there too, so the guide does not tell a contributor that an overlays token can run it.
func TestTheDevelopmentGuideNamesEveryCommandTheRootHelpSaysNeedsTheScopeFull(t *testing.T) {
	long := (&app{}).root().Long
	line := regexp.MustCompile(`(?m)^\s*CHAOSGW_TOKEN\s.*which need full.*$`).FindString(long)
	if line == "" {
		t.Fatalf("the root help has no CHAOSGW_TOKEN line that says which commands need full:\n%s", long)
	}
	var needFull []string
	for _, m := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(line, -1) {
		needFull = append(needFull, m[1])
	}
	if !slices.Contains(needFull, "token list|create|revoke") {
		t.Fatalf("the root help does not say that the token commands need full: %q", line)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "development.md"))
	if err != nil {
		t.Fatal(err)
	}
	guide := strings.Join(strings.Fields(string(raw)), " ")
	sentence := regexp.MustCompile("scope `overlays` does everything except (.*?)\\(scope `full`\\)").FindStringSubmatch(guide)
	if sentence == nil {
		t.Fatal("docs/development.md has no sentence \"scope `overlays` does everything except … (scope `full`)\"")
	}
	for _, c := range needFull {
		if !strings.Contains(sentence[1], "`"+c+"`") {
			t.Errorf("docs/development.md does not name `%s` among the commands that need the scope full: %q", c, sentence[0])
		}
	}
	commands := regexp.MustCompile(`\*\*Commands\.\*\* (.*?)Every command's`).FindStringSubmatch(guide)
	if commands == nil || !strings.Contains(commands[1], "`token list|create|revoke`") {
		t.Error("the **Commands.** list of the chaosctl section of docs/development.md does not name `token list|create|revoke`")
	}
}

// #180: --since and --until of `chaosctl audit` take an RFC 3339 time or a span back from now, in days or as a Go
// duration.
func TestAuditTimesAreRFC3339OrASpanBackFromNow(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{
		"2026-12-01T08:30:00Z":      "2026-12-01T08:30:00Z",
		"2026-12-01T09:30:00+01:00": "2026-12-01T08:30:00Z",
		"90m":                       "2026-12-22T10:30:00Z",
		"24h":                       "2026-12-21T12:00:00Z",
		"7d":                        "2026-12-15T12:00:00Z",
		"":                          "",
	} {
		if got, err := auditTime("since", in, now); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"yesterday", "-1h", "0s", "1d12h", "2026-12-01", "99999d"} {
		if _, err := auditTime("since", in, now); err == nil || !strings.Contains(err.Error(), "--since") {
			t.Errorf("%q: %v", in, err)
		}
	}
}

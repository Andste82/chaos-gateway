package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Andste82/chaos-gateway/internal/auth"
)

// #169: `chaosctl token list|create|revoke` against the API on the simulated kernel, run in-process like the other
// chaosctl tests (ctl_test.go), with the admin token of the harness (scope full) unless a test says otherwise.

var ctlTokenID = regexp.MustCompile(`id ([0-9a-f-]{36})\)`)

// tokenLine is the line of `chaosctl token list` whose first column is name (with " *" when marked), "" for none.
func tokenLine(out, name string) string {
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 && (f[0] == name || (len(f) > 1 && f[0]+" "+f[1] == name)) {
			return l
		}
	}
	return ""
}

func TestChaosctlCreatesATokenThatWorksAtOnceListsItWithoutItsValueAndRevokesItSoItsNextRequestGets401(t *testing.T) {
	g := ready(t)
	admin := g.token
	before := time.Now()
	r := g.ctl("token", "create", "ci", "--scope", "overlays", "--expires-in", "30d")
	if r.code != 0 {
		t.Fatalf("create: %+v", r)
	}
	// standard output is the value alone, so `> ci.token` catches exactly it; the rest goes to standard error
	value := strings.TrimSuffix(r.out, "\n")
	if !strings.HasPrefix(value, auth.TokenPrefix) || strings.ContainsAny(value, "\n ") {
		t.Fatalf("stdout is not one token line: %q", r.out)
	}
	if !strings.Contains(r.err, "created token ci (scope overlays, expires ") || !strings.Contains(r.err, " UTC, id ") ||
		!strings.Contains(r.err, "the value is shown only now") || strings.Contains(r.err, value) {
		t.Errorf("stderr: %q", r.err)
	}
	m := ctlTokenID.FindStringSubmatch(r.err)
	if m == nil {
		t.Fatalf("stderr names no id: %q", r.err)
	}
	id := m[1]

	// the new token works at once, within its scope
	g.token = value
	if r := g.ctl("overlay", "list"); r.code != 0 {
		t.Errorf("overlay list with the new token: %+v", r)
	}
	if r := g.ctl("token", "list"); r.code != 2 || !strings.Contains(r.err, `scope "full"`) {
		t.Errorf("token list with a token of scope overlays: %+v", r)
	}

	// the list shows it with its scope and expiry, never with a value
	g.token = admin
	r = g.ctl("token", "list")
	if r.code != 0 || strings.Contains(r.out+r.err, auth.TokenPrefix) {
		t.Fatalf("list: %+v", r)
	}
	if !strings.HasPrefix(r.out, "NAME") || !strings.Contains(strings.SplitN(r.out, "\n", 2)[0], "LAST USED") {
		t.Errorf("the header: %q", r.out)
	}
	f := strings.Fields(tokenLine(r.out, "ci"))
	// ci  overlays  2026-12-01 10:22  2026-12-01 10:22  2026-12-31 10:22  <id>: it was used by the overlay list above
	if len(f) != 9 || f[1] != "overlays" || f[8] != id {
		t.Fatalf("the row of ci: %q in\n%s", f, r.out)
	}
	exp, err := time.Parse("2006-01-02 15:04", f[6]+" "+f[7])
	if err != nil {
		t.Fatal(err)
	}
	if want := before.UTC().Add(30 * 24 * time.Hour); exp.Before(want.Add(-time.Minute)) || exp.After(want.Add(time.Minute)) {
		t.Errorf("expires %v, want about %v", exp, want)
	}
	r = g.ctl("token", "list", "--json")
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.out), &page) != nil || strings.Contains(r.out, `"token"`) || strings.Contains(r.out, auth.TokenPrefix) {
		t.Fatalf("list --json: %+v", r)
	}
	found := false
	for _, it := range page.Items {
		found = found || (it["id"] == id && it["name"] == "ci" && it["scope"] == "overlays" && it["expires_at"] != nil)
	}
	if !found {
		t.Errorf("list --json has no ci: %s", r.out)
	}

	// revoked, its next request gets 401
	if r := g.ctl("token", "revoke", "ci"); r.code != 0 || r.out != "revoked token ci ("+id+")\n" {
		t.Fatalf("revoke: %+v", r)
	}
	g.token = value
	if r := g.ctl("overlay", "list"); r.code != 2 || !strings.Contains(r.err, "401") {
		t.Errorf("overlay list with the revoked token: %+v", r)
	}

	// the audit has both, with the token's id and name, and never its value
	g.token = admin
	a := g.do("GET", "/audit?limit=500", nil, nil, nil)
	if a.Status != 200 || strings.Contains(string(a.Body), value) || strings.Contains(string(a.Body), auth.TokenPrefix) {
		t.Fatalf("audit: %d (the value must not be in it)", a.Status)
	}
	actions := map[string]map[string]any{}
	for _, i := range a.json(t)["items"].([]any) {
		e := i.(map[string]any)
		if o, _ := e["object"].(map[string]any); o != nil && o["id"] == id {
			actions[e["action"].(string)] = e
		}
	}
	for _, act := range []string{"token.create", "token.delete"} {
		e := actions[act]
		if e == nil {
			t.Errorf("no %s entry for %s", act, id)
			continue
		}
		if o := e["object"].(map[string]any); o["kind"] != "token" || o["name"] != "ci" {
			t.Errorf("%s: %v", act, e)
		}
	}
	if e := actions["token.create"]; e != nil && e["detail"] != "scope overlays" {
		t.Errorf("token.create detail: %v", e)
	}
}

func TestChaosctlTokenCreateChecksItsFlagsAndWritesTheValueToAFileWithMode0600(t *testing.T) {
	g := ready(t)
	count := len(g.au.ListTokens())
	for _, args := range [][]string{
		{"token", "create", "ci"},
		{"token", "create", "ci", "--scope", "service"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "0d"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "-1h"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "soon"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "1ms"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "30s"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "1d12h"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "3651d"},
		{"token", "create", "ci", "--scope", "read", "--expires-in", "200000d"},
		{"token", "create", "--scope", "read"},
	} {
		if r := g.ctl(args...); r.code != 2 || r.out != "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := g.ctl("token", "create", "ci"); !strings.Contains(r.err, "--scope is required: read, overlays or full") {
		t.Errorf("without --scope: %+v", r)
	}
	if r := g.ctl("token", "create", "ci", "--scope", "read", "--expires-in", "3651d"); !strings.Contains(r.err, "--expires-in must be between 1m and 3650d") {
		t.Errorf("3651d: %+v", r)
	}
	if n := len(g.au.ListTokens()); n != count {
		t.Fatalf("a refused flag reached the gateway: %d tokens, want %d", n, count)
	}
	// the gateway's own refusal, with the field
	if r := g.ctl("token", "create", strings.Repeat("x", 65), "--scope", "read"); r.code != 2 || !strings.Contains(r.err, "/name") {
		t.Errorf("a 65-character name: %+v", r)
	}

	// --out into a directory that does not exist: refused before the gateway makes a token whose value would be lost
	if r := g.ctl("token", "create", "ci", "--scope", "full", "--out", filepath.Join(t.TempDir(), "missing", "ci.token")); r.code != 2 || r.out != "" || !strings.Contains(r.err, "no token was created") {
		t.Errorf("--out into a missing directory: %+v", r)
	}
	if n := len(g.au.ListTokens()); n != count {
		t.Fatalf("an --out that cannot be written made a token: %d tokens, want %d", n, count)
	}

	// --out: the value goes to a file of mode 0600, standard output stays empty
	file := filepath.Join(t.TempDir(), "ci.token")
	r := g.ctl("token", "create", "ci", "--scope", "read", "--out", file)
	if r.code != 0 || r.out != "" || !strings.Contains(r.err, "wrote "+file) {
		t.Fatalf("--out: %+v", r)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v %v", st, err)
	}
	b, _ := os.ReadFile(file)
	if v := strings.TrimSpace(string(b)); !strings.HasPrefix(v, auth.TokenPrefix) || strings.Contains(r.err, v) {
		t.Errorf("the file holds %q", b)
	}

	// --json: the answer with the value; with --out the value is in the file only
	r = g.ctl("token", "create", "ci-json", "--scope", "read", "--json")
	var made map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.out), &made) != nil || !strings.HasPrefix(fmt.Sprint(made["token"]), auth.TokenPrefix) || !strings.Contains(r.out, `"token": "cgw_`) {
		t.Errorf("--json: %+v", r)
	}
	// without --expires-in the token never expires
	if _, ok := made["expires_at"]; ok {
		t.Errorf("a token without --expires-in has an expiry: %v", made)
	}
	file2 := filepath.Join(t.TempDir(), "ci2.token")
	r = g.ctl("token", "create", "ci-json-out", "--scope", "read", "--json", "--out", file2)
	made = nil
	if r.code != 0 || json.Unmarshal([]byte(r.out), &made) != nil || made["name"] != "ci-json-out" || strings.Contains(r.out, `"token"`) || strings.Contains(r.out, auth.TokenPrefix) {
		t.Errorf("--json --out: %+v", r)
	}
	if b, _ := os.ReadFile(file2); !strings.HasPrefix(string(b), auth.TokenPrefix) {
		t.Errorf("--json --out file: %q", b)
	}

	// minutes are fine for a token that lives for one CI job
	before := time.Now()
	r = g.ctl("token", "create", "ci-90m", "--scope", "read", "--expires-in", "90m", "--json")
	made = nil
	if r.code != 0 || json.Unmarshal([]byte(r.out), &made) != nil {
		t.Fatalf("90m: %+v", r)
	}
	exp, err := time.Parse(time.RFC3339Nano, fmt.Sprint(made["expires_at"]))
	if err != nil || exp.Before(before.Add(89*time.Minute)) || exp.After(time.Now().Add(91*time.Minute)) {
		t.Errorf("90m expires at %v (%v)", made["expires_at"], err)
	}
}

func TestChaosctlTokenRevokeRefusesAnAmbiguousNameAndTakesAnIdOrAName(t *testing.T) {
	g := ready(t)
	mk := func(name string) string {
		t.Helper()
		tok, _, err := g.au.CreateToken(name, auth.Scope("read"), 0)
		if err != nil {
			t.Fatal(err)
		}
		return tok.ID
	}
	has := func(id string) bool {
		for _, tok := range g.au.ListTokens() {
			if tok.ID == id {
				return true
			}
		}
		return false
	}
	ci1, ci2 := mk("ci"), mk("ci")
	r := g.ctl("token", "revoke", "ci")
	if r.code != 2 || !strings.Contains(r.err, "2 tokens are named ci; revoke one by its id: ") || !strings.Contains(r.err, ci1) || !strings.Contains(r.err, ci2) {
		t.Errorf("an ambiguous name: %+v", r)
	}
	if !has(ci1) || !has(ci2) {
		t.Fatal("an ambiguous name revoked a token")
	}
	if r := g.ctl("token", "revoke", ci1); r.code != 0 || has(ci1) || !has(ci2) {
		t.Errorf("by id: %+v", r)
	}
	// the name is unique now; --json prints the revoked token, without a value
	r = g.ctl("token", "revoke", "ci", "--json")
	var gone map[string]any
	if r.code != 0 || has(ci2) || json.Unmarshal([]byte(r.out), &gone) != nil || gone["id"] != ci2 || gone["name"] != "ci" || strings.Contains(r.out, `"token"`) {
		t.Errorf("by a name that is unique now, --json: %+v", r)
	}

	// a name that looks like an id but is none is still a name
	uuidName := uuid.NewString()
	byName := mk(uuidName)
	if r := g.ctl("token", "revoke", uuidName); r.code != 0 || has(byName) {
		t.Errorf("a token named like a UUID: %+v", r)
	}
	// an id wins over a name: a token named like another token's id leaves the id's token to it
	target := mk("target")
	decoy := mk(target)
	if r := g.ctl("token", "revoke", target); r.code != 0 || has(target) || !has(decoy) || !strings.Contains(r.out, "revoked token target ("+target+")") {
		t.Errorf("the id first: %+v", r)
	}

	for _, arg := range []string{"nobody", uuid.NewString()} {
		if r := g.ctl("token", "revoke", arg); r.code != 2 || !strings.Contains(r.err, "no token "+arg) {
			t.Errorf("%s: %+v", arg, r)
		}
	}
}

func TestChaosctlTokenListMarksTheTokenItRunsWithAndRevokeWarnsWhenItRevokesItsOwn(t *testing.T) {
	g := ready(t)
	_, boot, err := g.au.CreateToken("boot", auth.Scope("full"), 0)
	if err != nil {
		t.Fatal(err)
	}
	// a token that has expired already, and one that was never used and never expires
	if _, _, err := g.au.CreateToken("gone", auth.Scope("read"), time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.au.CreateToken("idle", auth.Scope("read"), 0); err != nil {
		t.Fatal(err)
	}
	g.token = boot
	r := g.ctl("token", "list")
	if r.code != 0 || tokenLine(r.out, "boot *") == "" || !strings.Contains(r.err, "* the token this command uses") {
		t.Fatalf("list: %+v", r)
	}
	// gone  read  <created>  never  expired <date>  <id>; idle  read  <created>  never  never  <id>
	if f := strings.Fields(tokenLine(r.out, "gone")); len(f) != 9 || f[4] != "never" || f[5] != "expired" {
		t.Errorf("the expired token: %q", f)
	}
	if f := strings.Fields(tokenLine(r.out, "idle")); len(f) != 7 || f[4] != "never" || f[5] != "never" {
		t.Errorf("the token never used that never expires: %q", f)
	}
	// the harness's admin token (test-full) is listed without the mark
	if strings.Count(r.out, " *") != 1 || tokenLine(r.out, "test-full") == "" {
		t.Errorf("only boot is marked: %s", r.out)
	}
	r = g.ctl("token", "revoke", "boot")
	if r.code != 0 || !strings.HasPrefix(r.out, "revoked token boot (") || !strings.Contains(r.err, "this was the token chaosctl used: its next request gets 401") {
		t.Fatalf("revoke itself: %+v", r)
	}
	if r := g.ctl("token", "list"); r.code != 2 || !strings.Contains(r.err, "401") {
		t.Errorf("after revoking itself: %+v", r)
	}
	// revoking another token gives no warning
	g.mintToken("full")
	other, _, _ := g.au.CreateToken("other", auth.Scope("read"), 0)
	if r := g.ctl("token", "revoke", other.ID); r.code != 0 || strings.Contains(r.err, "this was the token") {
		t.Errorf("revoking another token: %+v", r)
	}
}

// buildChaosctl builds the chaosctl binary, as examples_test.go does. Without VCS stamping: in the privileged container
// of the level 1 jobs the checkout belongs to another user, and git refuses its status (CI run of PR #176). Where Go has
// no cache it can write, it builds with one of the test's own. The guest of the VM job (level 1b) runs test binaries that
// the host built (`go test -c`) and has no Go to build with, not even then (CI run 46863170698): there the test is skipped,
// as the level 0 job runs it. A build that fails for any other reason, a compile error of chaosctl, fails the test.
func buildChaosctl(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "chaosctl")
	build := func(env ...string) ([]byte, error) {
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "../../cmd/chaosctl")
		cmd.Env = append(os.Environ(), env...)
		return cmd.CombinedOutput()
	}
	out, err := build()
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("there is no go to build chaosctl with; the level 0 job runs this test")
	}
	if err != nil && strings.Contains(string(out), "failed to initialize build cache") {
		var again []byte
		if again, err = build("GOCACHE=" + t.TempDir()); err != nil {
			t.Skipf("go cannot build chaosctl here (no writable build cache, then: %s); the level 0 job runs this test", strings.TrimSpace(string(again)))
		}
		out = again
	}
	if err != nil {
		t.Fatalf("go build chaosctl: %v\n%s", err, out)
	}
	return bin
}

// #169 acceptance "use it right away with chaosctl": the export line of the web app's token dialog, in the format
// that web/src/lib/tokens.test.ts pins ("sets the variables chaosctl reads in exactly this line"), run by sh in front of
// the real chaosctl binary with an environment of PATH and HOME only, then the dialog's curl line in the same shell.
func TestTheChaosctlLineOfTheTokenDialogRunsAsWritten(t *testing.T) {
	g := ready(t)
	bin := buildChaosctl(t)
	value := g.mustTokenOf("overlays")
	env := fmt.Sprintf("export CHAOSGW_URL='%s' CHAOSGW_TOKEN='%s'", g.ts.URL, value)
	const curl = `curl -H "Authorization: Bearer $CHAOSGW_TOKEN" "$CHAOSGW_URL/api/v1/auth/session"`
	run := func(script string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"PATH=" + filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(env + "\nchaosctl overlay list"); err != nil || !strings.HasPrefix(out, "ID") {
		t.Fatalf("the export line with chaosctl: %v\n%s", err, out)
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl on the PATH: the curl half is not run")
	}
	if out, err := run(env + "\n" + curl + " | grep -F '\"kind\":\"token\"'"); err != nil || !strings.Contains(out, `"scope":"overlays"`) {
		t.Fatalf("the curl line: %v\n%s", err, out)
	}
}

// #169, the same over https, the way a gateway is normally reached: the API served with the TLS configuration of
// the daemon (its own self-signed certificate), and the export line as the dialog writes it there, with the
// fingerprint of GET /system/certificate pinned (web/src/lib/tokens.test.ts pins the format, TokenResult.test.ts that
// the dialog takes the fingerprint from that answer). Without the pin chaosctl refuses the certificate, so the pin is
// what makes the line work at once.
func TestTheChaosctlLineOfTheTokenDialogPinsTheSelfSignedCertificateOverHTTPS(t *testing.T) {
	g := ready(t)
	bin := buildChaosctl(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no listener: %v", err)
	}
	hs := &http.Server{Handler: g.srv.Handler(), TLSConfig: g.certs.TLSConfig(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = hs.ServeTLS(l, "", "") }()
	t.Cleanup(func() { _ = hs.Close() })
	origin := "https://" + l.Addr().String()

	cert := g.do("GET", "/system/certificate", nil, nil, nil).json(t)
	fp, _ := cert["fingerprint_sha256"].(string)
	if cert["self_signed"] != true || fp == "" {
		t.Fatalf("the gateway's own certificate: %v", cert)
	}
	value := g.mustTokenOf("overlays")
	run := func(script string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"PATH=" + filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	pinned := fmt.Sprintf("export CHAOSGW_URL='%s' CHAOSGW_TOKEN='%s' CHAOSGW_FINGERPRINT='%s'", origin, value, fp)
	if out, err := run(pinned + "\nchaosctl overlay list"); err != nil || !strings.HasPrefix(out, "ID") {
		t.Fatalf("the pinned export line with chaosctl: %v\n%s", err, out)
	}
	// the control: the line without the pin is refused, so the pin above is what made it work
	bare := fmt.Sprintf("export CHAOSGW_URL='%s' CHAOSGW_TOKEN='%s'", origin, value)
	if out, err := run(bare + "\nchaosctl overlay list"); err == nil || strings.HasPrefix(out, "ID") {
		t.Fatalf("chaosctl accepted the self-signed certificate without the pin:\n%s", out)
	}
}

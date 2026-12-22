package api_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Issue #180: every operation that changes something leaves an entry in the audit log. The table names the actions each
// write of the spec records; a new write of the spec fails the test until it is put here, with its actions or with the
// reason it records none.
var (
	auditedWrites = map[string][]string{
		"completeSetup":                   {"setup.complete"},
		"reset":                           {"overlay.reset"},
		"login":                           {"auth.login", "auth.login_failed"},
		"logout":                          {"auth.logout"},
		"changePassword":                  {"auth.password_change"},
		"createToken":                     {"token.create"},
		"deleteToken":                     {"token.delete"},
		"createRevision":                  {"revision.create"},
		"cloneRevision":                   {"revision.create"},
		"discardRevision":                 {"revision.discard"},
		"applyRevision":                   {"revision.apply", "revision.apply_failed"},
		"confirmRevision":                 {"revision.confirm"},
		"rollbackRevision":                {"revision.rollback"},
		"deleteWireGuardClientPrivateKey": {"wireguard.private_key_delete"},
		"runScenario":                     {"run.create"},
		"createRun":                       {"run.create"},
		"abortRun":                        {"run.abort"},
		"renewRun":                        {"run.renew"},
		"calibrateProbe":                  {"probe.calibrate"},
		"createOverlay":                   {"overlay.create", "overlay.replace", "overlay.apply_failed"},
		"deleteOverlay":                   {"overlay.delete"},
		"renewOverlay":                    {"overlay.renew"},
		"startCapture":                    {"capture.start"},
		"stopCapture":                     {"capture.stop"},
		"deleteCapture":                   {"capture.delete"},
		"runDiagnostic":                   {"diagnostic.run"},
		"regenerateTestCa":                {"tls.ca_regenerate"},
		"replaceCertificate":              {"certificate.install"},
		"resetCertificate":                {"certificate.reset"},
	}
	// writes that record nothing, and why
	unauditedWrites = map[string]string{
		"previewRevision": "a POST only for its body: it compiles a revision and changes nothing",
	}
	// the actions no write of the spec records: the reads of secrets and of the log, what the gateway does by itself,
	// and the reset of the password on the host (cmd/chaosgw)
	otherActions = []string{"revision.export_secrets", "capture.download_secret", "wireguard.export", "wireguard.private_key_consumed",
		"audit.export", "service.start", "service.stop", "service.safe_mode", "service.safe_mode_ended", "revision.rolled_back",
		"auth.password_reset"}
)

func TestEveryWriteOfTheSpecLeavesAnAuditEntry(t *testing.T) {
	literals := apiStringLiterals(t)
	var writes []string
	for _, o := range allSpecOperations(t) {
		// the internal operations are the observations of the service containers (leases, queries, handshakes): events,
		// not changes
		if o.Method == http.MethodGet || o.Internal {
			continue
		}
		writes = append(writes, o.ID)
		actions, audited := auditedWrites[o.ID]
		_, unaudited := unauditedWrites[o.ID]
		switch {
		case audited && unaudited:
			t.Errorf("%s is in both tables", o.ID)
		case !audited && !unaudited:
			t.Errorf("%s %s changes something and is in neither table: name the audit actions it records", o.Method, o.Path)
		}
		for _, a := range actions {
			if !literals[a] {
				t.Errorf("%s: the action %s is not in the code of the API", o.ID, a)
			}
		}
	}
	sort.Strings(writes)
	for id := range auditedWrites {
		if i := sort.SearchStrings(writes, id); i == len(writes) || writes[i] != id {
			t.Errorf("%s is in the table but is not a write of the spec any more", id)
		}
	}
	for id := range unauditedWrites {
		if i := sort.SearchStrings(writes, id); i == len(writes) || writes[i] != id {
			t.Errorf("%s is in the table but is not a write of the spec any more", id)
		}
	}
	if len(writes) < 30 {
		t.Errorf("only %d writes in the spec", len(writes))
	}
}

// Every action the gateway records has words on the Activity screen and in the recent events of the overview
// (web/src/lib/activity.ts), so none shows up there as its bare id.
func TestEveryAuditActionHasItsWordsInTheWebApp(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/lib/activity.ts")
	if err != nil {
		t.Fatal(err)
	}
	web := string(raw)
	literals := apiStringLiterals(t)
	// the service of cmd/chaosgw records its start and stop and the host's reset of the password itself
	var host strings.Builder
	for _, name := range []string{"../../cmd/chaosgw/admin.go", "../../cmd/chaosgw/api.go"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		host.Write(b)
	}
	all := append([]string{}, otherActions...)
	for _, as := range auditedWrites {
		all = append(all, as...)
	}
	for _, a := range all {
		if !strings.Contains(web, "'"+a+"':") {
			t.Errorf("the action %s has no words in web/src/lib/activity.ts", a)
		}
		if !literals[a] && !strings.Contains(host.String(), `"`+a+`"`) {
			t.Errorf("the action %s is in the table but not in the code", a)
		}
	}
}

// apiStringLiterals returns the string literals of the package's own code (not its tests): the actions it records are
// among them.
func apiStringLiterals(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
				if v, err := strconv.Unquote(l.Value); err == nil {
					out[v] = true
				}
			}
			return true
		})
	}
	return out
}

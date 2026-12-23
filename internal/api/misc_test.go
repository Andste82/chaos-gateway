package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	specpkg "github.com/Andste82/chaos-gateway/api"
	"github.com/Andste82/chaos-gateway/internal/audit"
	"github.com/Andste82/chaos-gateway/internal/clock"
	"github.com/Andste82/chaos-gateway/internal/compiler"
	"github.com/Andste82/chaos-gateway/internal/executor"
)

func TestIdempotencyKeys(t *testing.T) {
	g := ready(t)
	body := map[string]any{"uplink": map[string]any{"gateway": "203.0.113.11"}}
	h := map[string]string{"Content-Type": "application/merge-patch+json", "If-Match": `"1"`, "Idempotency-Key": "retry-me"}
	first := g.do("POST", "/revisions", body, h, nil)
	if first.Status != 201 {
		t.Fatalf("%d %s", first.Status, first.Body)
	}
	// the retry gets the same response, and no second revision exists
	second := g.do("POST", "/revisions", body, h, nil)
	if second.Status != 201 || string(second.Body) != string(first.Body) || second.Header.Get("Idempotent-Replay") != "true" || second.Header.Get("Location") != first.Header.Get("Location") {
		t.Fatalf("%d %s %v", second.Status, second.Body, second.Header)
	}
	if n := len(g.do("GET", "/revisions", nil, nil, nil).json(t)["items"].([]any)); n != 2 {
		t.Errorf("%d revisions", n)
	}
	// the same key with another body is refused
	other := map[string]any{"uplink": map[string]any{"gateway": "203.0.113.12"}}
	if r := g.do("POST", "/revisions", other, h, nil); r.Status != 422 || r.code(t) != "idempotency_conflict" {
		t.Errorf("%d %s", r.Status, r.Body)
	}
	// a key of another token is another key
	g.mintToken("full")
	if r := g.do("POST", "/revisions", other, h, nil); r.Status != 201 {
		t.Errorf("%d %s", r.Status, r.Body)
	}
	// an error is not remembered: the retry runs again
	bad := map[string]any{"uplink": map[string]any{"gateway": "nope"}}
	h2 := map[string]string{"Content-Type": "application/merge-patch+json", "If-Match": `"1"`, "Idempotency-Key": "fail-first"}
	if r := g.do("POST", "/revisions", bad, h2, nil); r.Status != 422 {
		t.Fatalf("%d", r.Status)
	}
	if r := g.do("POST", "/revisions", bad, h2, nil); r.Status != 422 || r.Header.Get("Idempotent-Replay") != "" {
		t.Errorf("%d %v", r.Status, r.Header)
	}
}

func TestConcurrentRequestsWithOneKeyDoOneThing(t *testing.T) {
	g := ready(t)
	body := map[string]any{"uplink": map[string]any{"gateway": "203.0.113.11"}}
	h := map[string]string{"Content-Type": "application/merge-patch+json", "If-Match": `"1"`, "Idempotency-Key": "race"}
	var wg sync.WaitGroup
	res := make([]resp, 5)
	for i := range res {
		wg.Add(1)
		go func() { defer wg.Done(); res[i] = g.do("POST", "/revisions", body, h, nil) }()
	}
	wg.Wait()
	for _, r := range res {
		if r.Status != 201 || string(r.Body) != string(res[0].Body) {
			t.Errorf("%d %s", r.Status, r.Body)
		}
	}
	if n := len(g.do("GET", "/revisions", nil, nil, nil).json(t)["items"].([]any)); n != 2 {
		t.Errorf("%d revisions for one key", n)
	}
}

// pathValue gives a path parameter a value of the right shape.
func pathValue(name string) string {
	switch name {
	case "revisionId":
		return "1"
	}
	return "00000000-0000-4000-8000-000000000001"
}

func fill(path string) string {
	for {
		i := strings.IndexByte(path, '{')
		if i < 0 {
			return path
		}
		j := strings.IndexByte(path, '}')
		path = path[:i] + pathValue(path[i+1:j]) + path[j+1:]
	}
}

func specOps(t *testing.T) (m5, later []struct {
	Method, Path, Milestone string
	Internal                bool
}) {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(specpkg.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	for path, item := range spec.Paths {
		for key, node := range item {
			m := strings.ToUpper(key)
			if m != "GET" && m != "POST" && m != "PUT" && m != "DELETE" && m != "PATCH" {
				continue
			}
			var o struct {
				Milestone string `yaml:"x-milestone"`
				Internal  bool   `yaml:"x-internal"`
			}
			if err := node.Decode(&o); err != nil {
				t.Fatal(err)
			}
			e := struct {
				Method, Path, Milestone string
				Internal                bool
			}{m, path, o.Milestone, o.Internal}
			if o.Milestone == "M5" || o.Milestone == "M6a" || o.Milestone == "M6b" || o.Milestone == "M8a" || o.Milestone == "M9" || o.Milestone == "M11" || o.Milestone == "M14" || o.Milestone == "M35a" || o.Milestone == "M12" || o.Milestone == "M15" || o.Milestone == "M17" || o.Milestone == "M20" || o.Milestone == "M21" || o.Milestone == "M22" || o.Milestone == "M23a" || o.Milestone == "M24" || o.Milestone == "M25" || o.Milestone == "M26" || o.Milestone == "M29" || o.Milestone == "M34" || o.Milestone == "I180" { // implemented in this build
				m5 = append(m5, e)
			} else {
				later = append(later, e)
			}
		}
	}
	return
}

// Every operation of the specification is implemented since M29 took the last ones (/system/certificate): there is no
// handler that answers unsupported_feature any more. An operation that the spec adds for a milestone that specOps does not
// list as implemented fails here on purpose; it is listed in specOps once its handler exists.
func TestNoOperationOfALaterMilestoneIsLeft(t *testing.T) {
	_, later := specOps(t)
	for _, o := range later {
		t.Errorf("%s %s (%s): the specification has it, no handler does; add the milestone to specOps with the handler", o.Method, o.Path, o.Milestone)
	}
}

func TestEveryOperationOfThisMilestoneExists(t *testing.T) {
	g := ready(t)
	m5, _ := specOps(t)
	if len(m5) != 108 { // 108 since issue #180 added the export of the audit log, 107 since M34 added the two public reads of the NTP server (GET /ntp/queries, GET /devices/{deviceId}/ntp), 105 since M34 added the two internal operations of the NTP server, 103 since M29 added the three operations of the HTTPS certificate, 100 since M26 added the metrics, 99 since M25 added the probes and their calibration, 97 since M24 added running a diagnostic, 96 since M23a added the storage of the captures, 95 since M22 added the regeneration of the test CA, the exchanges of the proxy and their log and the key log, 91 since M21 took the download of the test CA and the three operations of the TLS responder, 87 since M20 took the resolutions of the proxy, 86 since M17 added the six operations of the captures, 80 since M15 added the twelve operations of the scenarios and runs, 68 before; 62 until M14 added the rollback and the Linux state, 64 until P3-M14-03 added the Linux view of one object, 65 until M35a added the port forwards, 67 until issue #63 added the uplink traffic
		t.Fatalf("%d operations of M5", len(m5))
	}
	g.badRequest = true // every operation here is probed generically with an empty body
	for _, o := range m5 {
		var body any
		if o.Method == http.MethodPost || o.Method == http.MethodPut || o.Method == http.MethodPatch {
			body = map[string]any{}
		}
		path := fill(o.Path)
		if o.Method == http.MethodGet && o.Path == "/events" {
			continue // a stream: tested on its own
		}
		hdr := map[string]string{"If-Match": `"1"`}
		r := g.do(o.Method, path, body, hdr, nil)
		if r.Status >= 500 {
			t.Errorf("%s %s: %d %s", o.Method, o.Path, r.Status, truncate(r.Body))
		}
		if r.Status == 422 && strings.Contains(string(r.Body), "unsupported_feature") {
			t.Errorf("%s %s is not implemented", o.Method, o.Path)
		}
		if r.Status == 404 && strings.Contains(string(r.Body), "no such resource") {
			t.Errorf("%s %s is not routed", o.Method, o.Path)
		}
	}
	g.badRequest = false
}

// M6a-14 test: a failed read of the observed state degrades the health check, with a detail saying
// so, instead of staying silently healthy.
func TestHealthDegradesWhenObservationFails(t *testing.T) {
	g := dhcpGateway(t)
	g.k.SetFail(func(argv []string, stdin string) *executor.Result {
		if argv[0] == "conntrack" {
			return &executor.Result{Exit: 1, Stderr: "conntrack: netlink error\n"}
		}
		return nil
	})
	g.observe()
	hb := g.do("GET", "/system/health", nil, nil, nil).json(t)
	if hb["status"] != "degraded" {
		t.Fatalf("%v", hb)
	}
	comps, _ := hb["components"].([]any)
	var found bool
	for _, c := range comps {
		m := c.(map[string]any)
		if m["name"] == "api" && m["status"] == "degraded" && strings.Contains(fmt.Sprint(m["detail"]), "observation degraded") {
			found = true
		}
	}
	if !found {
		t.Errorf("%v", comps)
	}
}

func TestSystemEndpoints(t *testing.T) {
	g := ready(t)
	caps := g.do("GET", "/capabilities", nil, nil, nil).json(t)
	feats := fmt.Sprint(caps["features"])
	for _, f := range []string{"networks.wireguard", "routing.bird", "networks.lan", "tls.responder", "tls.cases", "dhcp.actions"} {
		if !strings.Contains(feats, f) {
			t.Errorf("capability %s is missing: %v", f, feats)
		}
	}
	// M8a: faults of the impairment family, M11: profile activations, M10: the mtu and tunnel families and the WireGuard actions, M9: access
	// rules, M20: DNS faults, M21: TLS cases, M23: DHCP actions, M34: time faults
	if fmt.Sprint(caps["overlay_kinds"]) != "[fault profile rule dns tls dhcp time wireguard]" || fmt.Sprint(caps["fault_families"]) != "[impairment mtu dns tls dhcp time tunnel]" || caps["version"] != "test" {
		t.Errorf("%v", caps)
	}
	// the limits of plan §3.3 (P2-AUDIT-15): 4095 fault ids, and the class limit of the architecture
	limits, _ := caps["limits"].(map[string]any)
	if limits["fault_ids"] != float64(4095) || limits["class_limit_per_interface"] != float64(compiler.DefaultClassLimit()) {
		t.Errorf("limits %v, want 4095 ids and %d classes", caps["limits"], compiler.DefaultClassLimit())
	}
	// a configured class limit is the one the capabilities report
	g6 := newGW(t, func(o *options) { o.classLimit = 6 })
	g6.finishSetup()
	if l, _ := g6.do("GET", "/capabilities", nil, nil, nil).json(t)["limits"].(map[string]any); l["class_limit_per_interface"] != float64(6) || l["fault_ids"] != float64(4095) {
		t.Errorf("with a class limit of 6: %v", l)
	}
	info := g.do("GET", "/system/info", nil, nil, nil).json(t)
	if info["version"] != "test" || info["boot_id"] != "boot-1" || info["api_version"] != "v1" || info["arch"] == nil {
		t.Errorf("%v", info)
	}
	// the health check works without credentials and then shows only the status; this fixture has
	// no DHCP, no service namespace and a DNS proxy that has never polled, so it is "degraded"
	// rather than "healthy" (M6b-05, M4-01)
	g.token = ""
	h := g.do("GET", "/system/health", nil, nil, nil)
	if h.Status != 200 || h.json(t)["status"] != "degraded" || h.json(t)["components"] != nil {
		t.Errorf("%d %s", h.Status, h.Body)
	}
	g.mintToken("read")
	hb := g.do("GET", "/system/health", nil, nil, nil).json(t)
	comps, _ := hb["components"].([]any)
	if len(comps) < 2 {
		t.Errorf("%v", hb)
	}
	names := map[string]bool{}
	for _, c := range comps {
		names[c.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"api", "executor", "kea", "svcns", "dns"} {
		if !names[want] {
			t.Errorf("missing component %q: %v", want, hb)
		}
	}
	if p := g.do("GET", "/system/preflight", nil, nil, nil).json(t); p["status"] == nil {
		t.Errorf("%v", p)
	}
	ifs := g.do("GET", "/system/interfaces", nil, nil, nil).json(t)["items"].([]any)
	roles := map[string]string{}
	for _, i := range ifs {
		m := i.(map[string]any)
		if a, ok := m["assigned"].(map[string]any); ok {
			roles[m["name"].(string)] = a["role"].(string)
		}
	}
	if roles["wan0"] != "uplink" || roles["mgmt0"] != "management" || roles["lan0"] != "network" || roles["lan1"] != "" {
		t.Errorf("%v", roles)
	}
}

func TestTheAuditLogRecordsWritesNotReads(t *testing.T) {
	g := ready(t)
	id := g.mustPatch(map[string]any{"uplink": map[string]any{"gateway": "203.0.113.11"}})
	g.apply(id)
	g.do("GET", "/state", nil, nil, nil)
	g.do("POST", "/auth/tokens", map[string]any{"name": "t", "scope": "read"}, nil, nil)
	r := g.do("GET", "/audit", nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	items := r.json(t)["items"].([]any)
	var actions []string
	for _, i := range items {
		e := i.(map[string]any)
		actions = append(actions, e["action"].(string))
		if e["actor"].(map[string]any)["type"] == nil || e["via"] == nil || e["time"] == nil {
			t.Errorf("%v", e)
		}
	}
	got := strings.Join(actions, ",")
	// newest first: the token, the apply, the creation, the setup's own confirm (M5-03) and completion
	if !strings.HasPrefix(got, "token.create,revision.apply,revision.create,revision.confirm,setup.complete") {
		t.Errorf("%s", got)
	}
	if strings.Contains(got, "state") {
		t.Errorf("a read in the log: %s", got)
	}
	// the secret never enters the log
	if strings.Contains(string(r.Body), "cgw_") {
		t.Errorf("a token value in the audit log")
	}
	p1 := g.do("GET", "/audit?limit=2", nil, nil, nil).json(t)
	if len(p1["items"].([]any)) != 2 || p1["next_cursor"] == nil {
		t.Errorf("%v", p1)
	}
	p2 := g.do("GET", "/audit?limit=2&cursor="+p1["next_cursor"].(string), nil, nil, nil).json(t)
	if p2["items"].([]any)[0].(map[string]any)["id"] == p1["items"].([]any)[0].(map[string]any)["id"] {
		t.Error("the cursor does not advance")
	}
	if r := g.do("GET", "/audit?since=2999-01-01T00:00:00Z", nil, nil, nil).json(t)["items"].([]any); len(r) != 0 {
		t.Errorf("%v", r)
	}
}

func TestTheAuditLogIsFilteredByTheServerAndNeedsTheScopeFull(t *testing.T) {
	g := ready(t)
	id := g.mustPatch(map[string]any{"uplink": map[string]any{"gateway": "203.0.113.11"}})
	g.apply(id)
	r := g.do("POST", "/auth/tokens", map[string]any{"name": "dashboard", "scope": "read"}, nil, nil)
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	readToken := r.json(t)["token"].(string)
	actions := func(path string) string {
		t.Helper()
		r := g.do("GET", path, nil, nil, nil)
		if r.Status != 200 {
			t.Fatalf("%s: %d %s", path, r.Status, r.Body)
		}
		var out []string
		for _, i := range r.json(t)["items"].([]any) {
			out = append(out, i.(map[string]any)["action"].(string))
		}
		return strings.Join(out, ",")
	}
	if got := actions("/audit?action=revision"); got != "revision.apply,revision.create,revision.confirm" {
		t.Errorf("the family revision: %s", got)
	}
	if got := actions(fmt.Sprintf("/audit?action=revision&revision=%d", id)); got != "revision.apply,revision.create" {
		t.Errorf("the revision %d: %s", id, got)
	}
	// the harness acts with a token of the scope full
	if got := actions("/audit?action=token.create&actor_type=token"); got != "token.create" {
		t.Errorf("%s", got)
	}
	if got := actions("/audit?action=token.create&actor_type=user"); got != "" {
		t.Errorf("%s", got)
	}
	if got := actions("/audit?actor_type=run"); got != "" {
		t.Errorf("no run has acted: %s", got)
	}
	if got := actions("/audit?object_kind=token&until=2000-01-01T00:00:00Z"); got != "" {
		t.Errorf("%s", got)
	}
	g.badRequest = true
	for _, q := range []string{"actor_type=robot", "via=mail", "action=Revision", "action=a.b.c", "until=yesterday"} {
		if r := g.do("GET", "/audit?"+q, nil, nil, nil); r.Status != 400 || r.code(t) != "bad_request" {
			t.Errorf("%s: %d %s", q, r.Status, r.Body)
		}
	}
	g.badRequest = false

	r = g.do("GET", "/audit/export?action=revision", nil, nil, nil)
	if r.Status != 200 || r.Header.Get("Content-Type") != "application/jsonl" || !strings.HasPrefix(r.Header.Get("Content-Disposition"), `attachment; filename="chaosgw-audit-`) {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Body)
	}
	lines := strings.Split(strings.TrimSuffix(string(r.Body), "\n"), "\n")
	var got []string
	for _, l := range lines {
		var e map[string]any
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		got = append(got, e["action"].(string))
	}
	// oldest first, and the export's own entry is not in it
	if s := strings.Join(got, ","); s != "revision.confirm,revision.create,revision.apply" {
		t.Errorf("the export: %s", s)
	}
	e, _, _ := g.log.List(auditFilter(), "", 1)
	if len(e) != 1 || e[0].Action != "audit.export" || e[0].Detail != "3 entries matching action=revision" {
		t.Errorf("the export is not recorded: %+v", e)
	}

	// a dashboard token reads the state, not who logged in from where
	g.token = readToken
	for _, path := range []string{"/audit", "/audit/export"} {
		if r := g.do("GET", path, nil, nil, nil); r.Status != 403 || r.code(t) != "forbidden" {
			t.Errorf("%s with the scope read: %d %s", path, r.Status, r.Body)
		}
	}
}

func TestProblemsAreProblemJSON(t *testing.T) {
	g := ready(t)
	for _, c := range []struct {
		method, path string
		status       int
		code         string
	}{
		{"GET", "/revisions/999", 404, "not_found"},
		{"GET", "/networks/ghost", 404, "not_found"},
		{"GET", "/nothing-here", 404, "not_found"},
	} {
		g.noContract = c.path == "/nothing-here"
		r := g.do(c.method, c.path, nil, nil, nil)
		if r.Status != c.status || r.code(t) != c.code {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.Status, r.Body)
		}
		p := r.json(t)
		if p["type"] != "https://chaos-gateway.dev/problems/"+c.code || p["title"] == nil || p["status"] != float64(c.status) {
			t.Errorf("%v", p)
		}
	}
	g.noContract = false
	// a method the route does not have
	g.noContract = true
	if r := g.do("PUT", "/state", nil, nil, nil); r.Status != 405 {
		t.Errorf("%d", r.Status)
	}
}

// M5-12 test: a method the path does not have gives 405 with an Allow header, not a bare 400.
func TestWrongMethodGives405WithAllow(t *testing.T) {
	g := ready(t)
	g.noContract = true
	r := g.do("PUT", "/state", nil, nil, nil)
	if r.Status != 405 || r.code(t) != "method_not_allowed" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	allow := r.Header.Get("Allow")
	if !strings.Contains(allow, "GET") {
		t.Errorf("Allow: %q", allow)
	}
}

// M5-04 test: a failing audit log marks the API component unhealthy.
func TestAFailingAuditLogMakesTheHealthUnhealthy(t *testing.T) {
	g := ready(t)
	if err := g.log.Close(); err != nil {
		t.Fatal(err)
	}
	// any write triggers an audit entry, which now fails
	g.mustPatch(map[string]any{"uplink": map[string]any{"gateway": "203.0.113.11"}})
	h := g.do("GET", "/system/health", nil, nil, nil)
	if h.Status != 503 || h.json(t)["status"] != "unhealthy" {
		t.Fatalf("%d %s", h.Status, h.Body)
	}
	comps := h.json(t)["components"].([]any)
	var found bool
	for _, c := range comps {
		m := c.(map[string]any)
		if m["name"] == "api" && m["status"] == "unhealthy" {
			found = true
		}
	}
	if !found {
		t.Errorf("%v", comps)
	}
}

// M5-01 test: the generation counter is persisted across a restart, over the API too.
func TestGenerationSurvivesAnAPIRestart(t *testing.T) {
	root := t.TempDir()
	g1 := newGW(t, func(o *options) { o.root = root })
	g1.finishSetup()
	gen1 := g1.do("GET", "/state", nil, nil, nil).json(t)["generation"].(float64)
	g1.close()

	g2 := newGW(t, func(o *options) { o.root = root })
	g2.mintToken("full")
	if _, err := g2.e.Barrier(context.Background()); err != nil {
		t.Fatal(err)
	}
	gen2 := g2.do("GET", "/state", nil, nil, nil).json(t)["generation"].(float64)
	if gen2 <= gen1 {
		t.Fatalf("generation did not continue across the restart: %v, then %v", gen1, gen2)
	}
}

// Issue #180 (I180-01): the audit log keeps its entries as long as settings.retention.audit of the applied revision
// says, and an applied revision that shortens it drops the older entries at once.
func TestTheAuditLogKeepsItsEntriesAsLongAsTheAppliedRevisionSays(t *testing.T) {
	clk := clock.NewFake(time.Now())
	g := newGW(t, func(o *options) { o.auditClock = clk })
	g.finishSetup()
	if _, err := g.log.Append(audit.Entry{Actor: audit.Actor{Type: "system", ID: "system"}, Via: "system", Action: "service.safe_mode"}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(48 * time.Hour)
	count := func(action string) int {
		t.Helper()
		page, _, err := g.log.List(audit.Filter{Action: action}, "", 1000)
		if err != nil {
			t.Fatal(err)
		}
		return len(page)
	}
	setRetention := func(d string) {
		t.Helper()
		if r := g.apply(g.mustPatch(map[string]any{"settings": map[string]any{"retention": map[string]any{"audit": d}}})); r.Status != 200 {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	}
	setRetention("72h")
	if count("service.safe_mode") != 1 {
		t.Fatal("an entry of two days ago was dropped with a retention of three days")
	}
	setRetention("24h")
	eventuallyTrue(t, "the entry of two days ago to go with a retention of a day", func() bool { return count("service.safe_mode") == 0 })
	if count("revision.apply") == 0 {
		t.Fatal("the entries of the last day were dropped too")
	}
}

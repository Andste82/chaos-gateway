package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Andste82/chaos-gateway/internal/compiler"
	"github.com/Andste82/chaos-gateway/internal/kea"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"
	"go.uber.org/goleak"
	"gopkg.in/yaml.v3"

	specpkg "github.com/Andste82/chaos-gateway/api"
	"github.com/Andste82/chaos-gateway/internal/api"
	"github.com/Andste82/chaos-gateway/internal/apply"
	"github.com/Andste82/chaos-gateway/internal/apply/kernelsim"
	"github.com/Andste82/chaos-gateway/internal/audit"
	"github.com/Andste82/chaos-gateway/internal/auth"
	"github.com/Andste82/chaos-gateway/internal/clock"
	"github.com/Andste82/chaos-gateway/internal/diag"
	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/executor"
	"github.com/Andste82/chaos-gateway/internal/ntpserver"
	"github.com/Andste82/chaos-gateway/internal/probe"
	"github.com/Andste82/chaos-gateway/internal/secrets"
	"github.com/Andste82/chaos-gateway/internal/store"
	"github.com/Andste82/chaos-gateway/internal/tlsresponder"
)

func TestMain(m *testing.M) {
	// the JUnit report and the event lines of a run are text for the contract check, not documents to decode
	openapi3filter.RegisterBodyDecoder("application/xml", openapi3filter.FileBodyDecoder)
	openapi3filter.RegisterBodyDecoder("application/jsonl", openapi3filter.FileBodyDecoder)
	openapi3filter.RegisterBodyDecoder("application/x-pcapng", openapi3filter.FileBodyDecoder)
	openapi3filter.RegisterBodyDecoder("application/vnd.tcpdump.pcap", openapi3filter.FileBodyDecoder)
	openapi3filter.RegisterBodyDecoder("application/x-pem-file", openapi3filter.FileBodyDecoder)
	auth.RefreshInterval = time.Millisecond // M5-09: don't sleep real time for a cross-process test
	goleak.VerifyTestMain(m)
}

const adminPassword = "correct horse battery staple"

// gw is the API server on a simulated kernel, with a real engine, real stores and the HTTP server
// of net/http/httptest in front. Every response is checked against api/openapi.yaml.
type gw struct {
	t      *testing.T
	k      *kernelsim.Kernel
	ex     *executor.Executor
	st     *store.Store
	sec    *secrets.Store
	au     *auth.Store
	log    *audit.Log
	e      *engine.Engine
	srv    *api.Server
	ts     *httptest.Server
	setup  string // the setup token
	client *http.Client
	router routers.Router
	doc    *openapi3.T
	// badRequest marks a request as deliberately invalid: checkContract skips validating it
	// against the spec (M5-19), since it exists to provoke a 4xx the spec itself would reject.
	badRequest bool
	// token is the bearer token of the default requests, "" for none
	token    string
	authPath string
	dhcp     *fakeDHCP
	// noContract turns the response check off for a call that is known to be outside the spec
	noContract bool
	// cap is the capturer the captures go to (M17), nil without a capture volume
	cap *fakeCapturer
	// root is the directory of the gateway's data
	root string
	// certs holds the certificates of the HTTPS listeners (M29)
	certs *api.Certificates
}

type options struct {
	// runner and namespace replace the simulated kernel (the testbed tests)
	runner    executor.Runner
	namespace string
	confirm   time.Duration
	// done skips the setup: the admin exists with adminPassword and revision 1 is the fixture
	done bool
	// serviceNS is the service namespace of the gateway services; resolvers the DNS proxy's upstream
	serviceNS string
	resolvers []netip.Addr
	// procDir is where the metrics endpoint reads the load and memory of the machine (empty: /proc)
	procDir string
	// apiExecWrap, when set, wraps the apply.Exec the API reads the kernel with (the engine has its own: execWrap).
	apiExecWrap func(apply.Exec) apply.Exec
	// version is the build version the API reports (empty: "test")
	version string
	// metricsTimeout is the deadline of each source the metrics endpoint reads (zero: the default of 3 s)
	metricsTimeout time.Duration
	// execWrap, when set, wraps the engine's apply.Exec (fault injection, e.g. a panicking goroutine).
	execWrap func(apply.Exec) apply.Exec
	// retryDelay is the engine's wait before it applies again after a failure (0: 10 s)
	retryDelay time.Duration
	// root reuses an existing data directory instead of a fresh t.TempDir(), to simulate a restart
	// on the same disk state (M5-01).
	root string
	// holderPID is the process whose namespace becomes the service namespace (M6b-03: a real one, not
	// the simulated kernel's bookkeeping)
	holderPID func() int
	// classLimit overrides the number of tc classes one interface may carry (0: the default)
	classLimit int
	// ui is the web app the server serves outside /api/ (nil: none)
	ui fs.FS
	// hostFS is the host root the executor reads netplan and NetworkManager from (nil: an empty one, so a
	// test never reads the machine's own configuration)
	hostFS fs.FS
	// preflight is the report of the checks made at start (nil: none was made); log the server's logger
	preflight func() *api.PreflightReport
	log       *slog.Logger
	// apiClock is the API server's clock (nil: the real one), for a test whose result must not depend on
	// how fast the machine runs, e.g. a cache with a lifetime
	apiClock clock.Clock
	// kernel, when set, prepares the simulated kernel before the engine starts and applies the active revision: a
	// reopened root whose revision needs the service namespace (the release data, issue #179) has it from the start,
	// as a gateway whose holder container is up before the API
	kernel func(*kernelsim.Kernel)
	// auditClock is the audit log's clock (nil: the real one). The log drops its entries after a year of it; a test that
	// opens an audit log written long ago (the release data, issue #179) sets it to the time the log was written.
	auditClock clock.Clock
	// hostClock says whether the host clock is synchronized, for the health of the NTP server (nil: synchronized; the
	// machine that runs the tests is not a reference)
	hostClock ntpserver.SyncState
	// maxRuns limits the queued and running runs (0: the default of the manager)
	maxRuns int
	// started is when the gateway process started (zero: now)
	started time.Time
	// noCaptures leaves out the capture volume (M17): a deployment that cannot record
	noCaptures bool
	// offlineAfter is the engine's (0: its default of a minute, on the real clock)
	offlineAfter time.Duration
	// captureQuota is the quota of the captures when the configuration names none (0: the default)
	captureQuota int64
	// captureMinFree is the free space of the capture volume below which the real executor of the testbed refuses and
	// stops captures (0: 10 percent)
	captureMinFree float64
	// diagnostics sets up the diagnostics (M24): the stack and the DNS servers they use
	diagnostics api.DiagnosticsConfig
	// probeNet is the stack a measurement from a probe runs on (M25): the tests have no namespaces, so it is a stack of the
	// loopback; nil leaves the executor's default. The DHCP client of a probe runs on a socket nobody answers.
	probeNet func(ns string) diag.Net
}

func newGW(t *testing.T, opts ...func(*options)) *gw {
	t.Helper()
	// The window must outlast a loaded machine: finishSetup confirms the setup revision a moment after
	// POST /setup, and with 2 s a loaded CI run let the window run out first (409 not_a_candidate). The tests of
	// the expiry itself set their own, short window.
	o := options{confirm: 30 * time.Second}
	for _, f := range opts {
		f(&o)
	}
	var k *kernelsim.Kernel
	runner := o.runner
	if runner == nil {
		k = kernelsim.New()
		k.AddLink("lan0", "02:00:00:00:00:01", "veth", true)
		k.AddLink("lan1", "02:00:00:00:01:01", "veth", true)
		k.AddLink("wan0", "02:00:00:00:02:01", "veth", true)
		k.SetAddr("wan0", "203.0.113.1/24")
		k.AddLink("mgmt0", "02:00:00:00:03:01", "veth", true)
		k.SetAddr("mgmt0", "192.168.56.1/24")
		k.SetMainDefault("192.168.56.254", "mgmt0")
		k.AddDockerChain()
		if o.kernel != nil {
			o.kernel(k)
		}
		runner = k
	}
	root := o.root
	if root == "" {
		root = t.TempDir()
	}
	sec, err := secrets.Open(filepath.Join(root, "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	eopts := []executor.Option{executor.WithBirdDir(t.TempDir()), executor.WithKeys(func(id string) (string, string, error) {
		kk, err := sec.WireGuard(id)
		return kk.PrivateKey, kk.PresharedKey, err
	})}
	if k != nil {
		eopts = append(eopts, executor.WithNetnsInode(k.NetnsInode))
	}
	if o.hostFS == nil {
		o.hostFS = fstest.MapFS{}
	}
	eopts = append(eopts, executor.WithHostRoot(o.hostFS))
	// a probe's DHCP socket (nobody answers: a test gives the probe its address by hand); the stack a measurement runs on only when asked
	eopts = append(eopts, executor.WithProbeSocket(func(string, string) (probe.Socket, error) { return &idleSocket{done: make(chan struct{})}, nil }))
	if o.probeNet != nil {
		eopts = append(eopts, executor.WithProbeNet(o.probeNet))
	}
	if o.runner != nil && !o.noCaptures {
		// the testbed: the real executor captures on the real interfaces, in the namespace of the gateway
		eopts = append(eopts, executor.WithCaptures(filepath.Join(root, "captures"), o.captureMinFree))
	}
	ex, err := executor.New(runner, eopts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ex.Close)
	st, err := store.Open(filepath.Join(root, "revisions"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authPath := filepath.Join(root, "secrets", "auth")
	au, err := auth.Open(authPath, auth.WithHashParams(auth.FastHashParams))
	if err != nil {
		t.Fatal(err)
	}
	var auditClock clock.Clock = &clock.Real{}
	if o.auditClock != nil {
		auditClock = o.auditClock
	}
	lg, err := audit.Open(filepath.Join(root, "audit"), auditClock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lg.Close() })
	fd := &fakeDHCP{}
	var eng apply.Exec = apply.Local{E: ex}
	if o.execWrap != nil {
		eng = o.execWrap(eng)
	}
	e, err := engine.New(engine.Config{Store: st, Exec: eng, Namespace: o.namespace, Secrets: sec, DHCP: fd, ServiceNS: o.serviceNS, ServiceHolderPID: o.holderPID, ClassLimit: o.classLimit, OfflineAfter: o.offlineAfter, RetryDelay: o.retryDelay,
		GenerationFile: filepath.Join(root, "api", "generation")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	var fc *fakeCapturer
	capCfg := func(c *api.Config) {}
	switch {
	case o.noCaptures:
	case o.runner != nil:
		capCfg = func(c *api.Config) { c.CapturesDir, c.CaptureQuota = filepath.Join(root, "captures"), o.captureQuota }
	default:
		fc = newFakeCapturer(filepath.Join(root, "captures"))
		capCfg = func(c *api.Config) {
			c.CapturesDir, c.Capturer, c.CaptureDiskFree, c.CaptureQuota = fc.dir, fc, fc.diskFree, o.captureQuota
		}
	}
	started := o.started
	if started.IsZero() {
		started = time.Now()
	}
	var apiExec apply.Exec = apply.Local{E: ex}
	if o.apiExecWrap != nil {
		apiExec = o.apiExecWrap(apiExec)
	}
	version := o.version
	if version == "" {
		version = "test"
	}
	apiCfg := api.Config{Engine: e, Store: st, Auth: au, Audit: lg, Secrets: sec, Exec: apiExec, Namespace: o.namespace, StateDir: filepath.Join(root, "api"),
		BootID: "boot-1", Started: started, Version: version, ConfirmTimeout: o.confirm, UI: o.ui, Preflight: o.preflight, Log: o.log, Clock: o.apiClock, RunMax: o.maxRuns,
		Resolvers: func() []netip.Addr {
			if len(o.resolvers) > 0 {
				return o.resolvers
			}
			return []netip.Addr{netip.MustParseAddr("192.0.2.53")}
		}}
	capCfg(&apiCfg)
	apiCfg.HostClock = o.hostClock
	if apiCfg.HostClock == nil {
		apiCfg.HostClock = ntpserver.Synchronized
	}
	apiCfg.Diagnostics = o.diagnostics
	apiCfg.ProcDir = o.procDir
	apiCfg.MetricsReadTimeout = o.metricsTimeout
	// the CAs of the TLS responder (M21): the API makes them when it starts, like the daemon
	apiCfg.TLSCADir = filepath.Join(root, "tlsca")
	if err := tlsresponder.EnsureCAs(apiCfg.TLSCADir, time.Now()); err != nil {
		t.Fatal(err)
	}
	// the HTTPS certificates (M29): the gateway's own, as the daemon makes it
	certs, err := api.OpenCertificates(filepath.Join(root, "secrets", "tls"), []string{"gateway.test"}, nil, time.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	apiCfg.Certificates = certs
	srv, err := api.New(apiCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(specpkg.Spec)
	if err != nil {
		t.Fatal(err)
	}
	doc.Servers = openapi3.Servers{{URL: "http://localhost/api/v1"}}
	router, err := legacy.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	g := &gw{t: t, k: k, ex: ex, st: st, sec: sec, au: au, log: lg, e: e, srv: srv, ts: ts, client: &http.Client{Jar: jar, Timeout: time.Minute}, router: router, doc: doc, authPath: authPath, dhcp: fd, cap: fc, root: root, certs: certs}
	switch {
	case o.done:
		g.completeSetupDirectly()
	case o.root != "":
		// a reopened root (M5-01's restart test) may already have a completed setup; a fresh root
		// never does, so any other error here is still fatal.
		tok, err := au.NewSetupToken()
		if err != nil && !errors.Is(err, auth.ErrSetupDone) {
			t.Fatal(err)
		}
		g.setup = tok
	default:
		tok, err := au.NewSetupToken()
		if err != nil {
			t.Fatal(err)
		}
		g.setup = tok
	}
	return g
}

// completeSetupDirectly does what POST /setup does, without HTTP, and creates an admin token.
func (g *gw) completeSetupDirectly() {
	g.t.Helper()
	g.setup = "unused"
	if _, err := g.au.NewSetupToken(); err != nil {
		g.t.Fatal(err)
	}
	r := g.do("POST", "/setup", fixtureJSON(g.t), map[string]string{"X-Setup-Token": g.mustSetupToken()}, nil)
	_ = r
}

func (g *gw) mustSetupToken() string {
	tok, err := g.au.NewSetupToken()
	if err != nil {
		g.t.Fatal(err)
	}
	return tok
}

// fixture is the WireGuard testbed configuration as the API takes it.
func fixture(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../compiler/testdata/wireguard.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := domain.DecodeConfiguration(raw, domain.FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(cfg)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func fixtureJSON(t *testing.T) any {
	t.Helper()
	return map[string]any{"admin_password": adminPassword, "configuration": fixture(t)}
}

// resp is a response.
type resp struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r resp) json(t testing.TB) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, r.Body)
	}
	return m
}

func (r resp) code(t testing.TB) string {
	t.Helper()
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("status %d is not a problem: %q\n%s", r.Status, r.Header.Get("Content-Type"), r.Body)
	}
	c, _ := r.json(t)["code"].(string)
	return c
}

// do sends a request. body is marshalled to JSON unless it is a string or []byte.
func (g *gw) do(method, path string, body any, headers map[string]string, mod func(*http.Request)) resp {
	g.t.Helper()
	var rdr io.Reader
	var sentBody []byte
	ct := ""
	switch b := body.(type) {
	case nil:
	case string:
		sentBody = []byte(b)
		rdr = bytes.NewReader(sentBody)
		ct = "application/json"
	case []byte:
		sentBody = b
		rdr = bytes.NewReader(sentBody)
		ct = "application/json"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			g.t.Fatal(err)
		}
		sentBody = raw
		rdr = bytes.NewReader(sentBody)
		ct = "application/json"
	}
	req, err := http.NewRequest(method, g.ts.URL+"/api/v1"+path, rdr)
	if err != nil {
		g.t.Fatal(err)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	if mod != nil {
		mod(req)
	}
	res, err := g.client.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	r := resp{Status: res.StatusCode, Header: res.Header, Body: raw}
	if !g.noContract {
		g.checkContract(method, path, req, sentBody, r)
	}
	return r
}

// checkContract validates the sent request and the response against the OpenAPI document: status,
// headers, content type and body schema (M5-19). A deliberately invalid request (g.badRequest)
// skips the request half: it exists to provoke the 4xx the spec itself would reject it with.
func (g *gw) checkContract(method, path string, sent *http.Request, sentBody []byte, r resp) {
	g.t.Helper()
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/yaml") {
		g.checkYAMLConfiguration(method, path, r)
		return
	}
	u, _ := url.Parse("http://localhost/api/v1" + path)
	var body io.Reader
	if sentBody != nil {
		body = bytes.NewReader(sentBody)
	}
	vreq, _ := http.NewRequest(method, u.String(), body)
	for k, vs := range sent.Header {
		for _, v := range vs {
			vreq.Header.Add(k, v)
		}
	}
	route, params, err := g.router.FindRoute(vreq)
	if err != nil {
		g.t.Errorf("%s %s is not in the spec: %v", method, path, err)
		return
	}
	reqIn := &openapi3filter.RequestValidationInput{Request: vreq, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}}
	if !g.badRequest {
		if err := openapi3filter.ValidateRequest(context.Background(), reqIn); err != nil {
			g.t.Errorf("%s %s: the sent request does not match the spec: %v", method, path, err)
		}
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "text/event-stream") {
		return
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: reqIn,
		Status:                 r.Status,
		Header:                 r.Header,
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	}
	in.SetBodyBytes(r.Body)
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		g.t.Errorf("%s %s → %d does not match the spec: %v\n%s", method, path, r.Status, err, truncate(r.Body))
	}
}

// checkYAMLConfiguration validates a YAML export against the Configuration schema by converting it
// to JSON first: kin-openapi's own YAML content-type handling decodes numbers differently than the
// schema check expects (M5-19).
func (g *gw) checkYAMLConfiguration(method, path string, r resp) {
	g.t.Helper()
	if r.Status != 200 {
		return
	}
	var doc any
	if err := yaml.Unmarshal(r.Body, &doc); err != nil {
		g.t.Errorf("%s %s: invalid YAML: %v\n%s", method, path, err, truncate(r.Body))
		return
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		g.t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		g.t.Fatal(err)
	}
	name := "Configuration"
	if strings.HasPrefix(path, "/scenarios/") {
		name = "Scenario" // the YAML of one stored scenario
	}
	schema := g.doc.Components.Schemas[name]
	if schema == nil {
		g.t.Fatalf("the spec has no %s schema", name)
	}
	if err := schema.Value.VisitJSON(v); err != nil {
		g.t.Errorf("%s %s: the YAML export does not match %s: %v\n%s", method, path, name, err, truncate(r.Body))
	}
}

func truncate(b []byte) string {
	if len(b) > 1500 {
		return string(b[:1500]) + "…"
	}
	return string(b)
}

// finishSetup runs POST /setup and logs in with a token: from here the default requests are
// authenticated with an admin token.
func (g *gw) finishSetup() {
	g.t.Helper()
	r := g.do("POST", "/setup", fixtureJSON(g.t), map[string]string{"X-Setup-Token": g.setup}, nil)
	if r.Status != 200 {
		g.t.Fatalf("setup: %d %s", r.Status, r.Body)
	}
	body := r.json(g.t)
	g.mintToken("full")
	// the setup always needs confirming now (M5-03); every other test's fixture assumes an active
	// revision, so confirm it the same way a real admin would right after finishing the setup.
	if body["status"] == "pending_confirm" {
		id := int64(body["revision"].(float64))
		if cf := g.do("POST", "/revisions/"+itoa(id)+"/confirm", nil, nil, nil); cf.Status != 200 {
			g.t.Fatalf("confirming the setup: %d %s", cf.Status, cf.Body)
		}
	}
}

// mintToken creates a token directly in the store and makes it the default.
func (g *gw) mintToken(scope string) string {
	g.t.Helper()
	_, v, err := g.au.CreateToken("test-"+scope, auth.Scope(scope), 0)
	if err != nil {
		g.t.Fatal(err)
	}
	g.token = v
	return v
}

// ready is a gateway whose setup is finished and that has an admin token.
func ready(t *testing.T) *gw {
	t.Helper()
	g := newGW(t)
	g.finishSetup()
	return g
}

func (g *gw) activeID() int64 { return g.st.ActiveID() }

// close shuts the harness's server, engine and stores down ahead of the test's own t.Cleanup, so a
// second harness can reopen the same root (M5-01's restart test). The later, registered cleanup
// calls are no-ops on the already-closed handles.
func (g *gw) close() {
	g.ts.Close()
	_ = g.srv.Close()
	g.e.Close()
	_ = g.st.Close()
	_ = g.log.Close()
	g.ex.Close()
}

func ifMatch(id int64) map[string]string {
	return map[string]string{"If-Match": `"` + itoa(id) + `"`}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// patch posts a JSON Merge Patch candidate against the active revision.
func (g *gw) patch(doc any) resp {
	g.t.Helper()
	return g.do("POST", "/revisions", doc, map[string]string{"Content-Type": "application/merge-patch+json", "If-Match": `"` + itoa(g.activeID()) + `"`}, nil)
}

func (g *gw) mustPatch(doc any) int64 {
	g.t.Helper()
	r := g.patch(doc)
	if r.Status != 201 {
		g.t.Fatalf("patch: %d %s", r.Status, r.Body)
	}
	return int64(r.json(g.t)["id"].(float64))
}

func (g *gw) apply(id int64) resp {
	g.t.Helper()
	return g.do("POST", "/revisions/"+itoa(id)+"/apply", nil, nil, nil)
}

func auditFilter() audit.Filter { return audit.Filter{} }

// resetPasswordFromOutside does what `chaosgw admin reset-password` does: it opens the auth
// directory in another store object and sets the password.
func resetPasswordFromOutside(t *testing.T, g *gw, pw string) {
	t.Helper()
	cli, err := auth.Open(g.authDir(), auth.WithHashParams(auth.FastHashParams))
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.ResetPassword(pw); err != nil {
		t.Fatal(err)
	}
	// the file's time has to be newer than what the running process has seen
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(filepath.Join(g.authDir(), "auth.json"), later, later)
}

func (g *gw) authDir() string { return g.authPath }

func nowUnix() int64 { return time.Now().Unix() }

// pollWireGuardOnce makes the engine read the WireGuard state once, through its public poller.
func (g *gw) pollWireGuardOnce() {
	g.t.Helper()
	if err := g.e.PollWireGuard(context.Background(), 20*time.Millisecond); err != nil {
		return // already polling
	}
	time.Sleep(300 * time.Millisecond)
}

func toMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// fakeDHCP is the DHCP server of the API tests: it accepts every configuration and has the leases
// the test gives it.
type fakeDHCP struct {
	mu     sync.Mutex
	leases []kea.Lease
	err    error
	// leasesErr, when set, fails the reads of the leases (Kea's control socket not up yet)
	leasesErr error
	// deleted are the calls of DeleteLeases: the subnet and the MAC addresses
	deleted []fakeDeletion
	// refuse, when set, is what Test answers for a configuration with this domain option (a server that refuses it)
	refuse string
	// applied is the last configuration the engine applied (Apply or Reopen), nil before the first
	applied *compiler.KeaTarget
}

type fakeDeletion struct {
	subnet int
	macs   []string
}

func (f *fakeDHCP) DeleteLeases(_ context.Context, subnet int, macs []string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, fakeDeletion{subnet, macs})
	return len(f.leases), nil
}

func (f *fakeDHCP) deletions() []fakeDeletion {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeDeletion(nil), f.deleted...)
}

func (f *fakeDHCP) Apply(_ context.Context, t *compiler.KeaTarget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil {
		f.applied = t
	}
	return f.err
}

// lastApplied is the configuration the DHCP server was given last.
func (f *fakeDHCP) lastApplied() *compiler.KeaTarget {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.applied
}

func (f *fakeDHCP) setErr(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }

func (f *fakeDHCP) Reopen(ctx context.Context, t *compiler.KeaTarget) error { return f.Apply(ctx, t) }

func (f *fakeDHCP) Test(_ context.Context, t *compiler.KeaTarget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t != nil && f.refuse != "" {
		for _, s := range t.Config.Subnets {
			if s.Domain == f.refuse {
				return &kea.Error{Command: "config-test", Result: 1, Text: "option data is not valid"}
			}
		}
	}
	return nil
}

func (f *fakeDHCP) setRefuse(domain string) { f.mu.Lock(); f.refuse = domain; f.mu.Unlock() }

func (f *fakeDHCP) Leases(context.Context) ([]kea.Lease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leasesErr != nil {
		return nil, f.leasesErr
	}
	return append([]kea.Lease(nil), f.leases...), nil
}

func (f *fakeDHCP) setLeasesErr(err error) { f.mu.Lock(); f.leasesErr = err; f.mu.Unlock() }

func (f *fakeDHCP) set(l ...kea.Lease) { f.mu.Lock(); f.leases = l; f.mu.Unlock() }

func context_(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

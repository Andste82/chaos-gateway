//go:build releasedata

package api_test

// The generator of the release data of v1.2.0 (issue #179). It is compiled only inside a worktree of the tag v1.2.0,
// where tools/releasedata/generate.sh copies it into internal/api as zz_releasedata_test.go: it runs the real code
// of the release through the release's own API test harness and HTTP API, and leaves the harness's data directory as
// the release wrote it. Every name in it starts with rd, so that nothing collides with the helpers of the release;
// it uses only harness functions that exist at v1.2.0 (newGW, do, apply, finishSetupWith, postRun, waitRun, run,
// observe, eventuallyTrue, close, newCert, put, fingerprint, g.e, g.k, g.au, g.dhcp, g.activeID, g.e.RetiringTC). The release data tests
// of the tag (releasedata*_test.go) are not there: generate.sh removes them, so nothing of theirs is used.
//
// It is the generator of v1.1.0 (tools/releasedata/v1.1.0/) with what v1.2.0 can do and stores on top: faults that
// apply to forwarded connections (M35b: a second port forward, from the management side, to Camera_Hall, and an
// impairment fault on the forward's target port and an MTU fault of the mode icmp toward the management subnet, both of
// Camera_Hall; esp32-42's faults apply to the forward from the uplink), the retention of the audit log as an applied
// setting (settings.retention.audit, shorter than the default year but far longer than the data has to live) beside the
// deprecated settings.retention.events, which is still accepted, and what v1.2.0 writes to the audit log on top: the
// renewal of an overlay and of a run (overlay.renew, run.renew; the first run of lab-outage has a lease) and an export of
// the log (GET /audit/export, which records itself as audit.export), whose file is in expected/ for the reopen to export
// again. The store is at schema version 2, as v1.1.0 and v1.2.0 write it.
//
// It writes, under $CHAOSGW_RELEASEDATA_OUT:
//   - data/: the harness root (the store, the secrets, the audit log, the runs, the test CA, the captures, ...);
//   - expected/: what the release's API served from that data, for the reopen test to compare with;
//   - partial-manifest.json: the values only the generator knows (tokens, passwords, ids, keys, the simulated host).
//
// The lab is $CHAOSGW_RELEASEDATA_LAB (tools/releasedata/v1.2.0/lab.yaml).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/apply/kernelsim"
	"github.com/Andste82/chaos-gateway/internal/auth"
	"github.com/Andste82/chaos-gateway/internal/clock"
	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/kea"
	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/store"
)

const (
	rdRelease        = "v1.2.0"
	rdServiceNS      = "cgsvc"
	rdNewPassword    = "release data password v1.2.0"
	rdIdempotencyKey = "rd-idem-4"
	rdIoT            = "0b7c6a3e-1f2d-4c5b-9a8e-7d6c5b4a3f21"
	rdBench          = "1c8d7b4f-2a3e-4d6c-8b9f-8e7d6c5b4a32"
	rdHub            = "4e2f9d1c-8b3a-4f6e-a1d7-2c9b8e7f6a54"
	rdAdminHub       = "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"
	rdSiteB          = "c3d4e5f6-a7b8-4c9d-8e0f-1a2b3c4d5e6f"
	rdClientA        = "9a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	rdClientD        = "7f8091a2-bc3d-4e4f-8051-6c7d8e9fa0b1"
	rdClientE        = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d"
	rdLaptop         = "8091a2b3-cd4e-4f50-9162-7d8e9fa0b1c2"
	rdEsp            = "1d2e3f4a-5b6c-4d7e-8f9a-0b1c2d3e4f5a"
	rdBenchPC        = "2a3b4c5d-6e7f-4a8b-9c0d-1e2f3a4b5c6d"
	rdLabHost        = "2e3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a6b"
	rdCamera         = "b2c3d4e5-f6a7-4b8c-9d0e-1f2a3b4c5d6e"
	rdScenario       = "3d4e5f6a-7b8c-4d9e-8f1a-2b3c4d5e6f71"
	rdScenario2      = "4e5f6a7b-8c9d-4e0f-9a2b-3c4d5e6f7a82"
	rdScenarioTime   = "5a6b7c8d-9e0f-4a1b-8c2d-3e4f5a6b7c83"
	rdRuleNoDot      = "6c7d8e9f-0a1b-4c2d-8e4f-5a6b7c8d9e0f"
	rdRuleEspDoT     = "c4d5e6f7-0179-4a8b-9c0d-1e2f3a4b5c6e"
	rdTLSName        = "gateway.test"
	rdCamForward     = "8e9fa0b1-c2d3-4e4f-9a5b-6c7d8e9fa0b2"
	// rdRenamedA is rA's name from revision 2 on: a client that is applied, renamed without a new key or export (#167)
	rdRenamedA = "rA-field"
	// rdEspAddr is esp32-42's address while it has a lease (its fixed_ip)
	rdEspAddr = "10.10.0.42"
)

// rdDefaultCost is how auth.DefaultHashParams of v1.2.0 shows in a PHC hash string.
var rdDefaultCost = fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$", auth.DefaultHashParams.Memory, auth.DefaultHashParams.Time, auth.DefaultHashParams.Threads)

// rdManifest is partial-manifest.json; tools/releasedata adds the store's schema versions and the files' hashes.
type rdManifest struct {
	Release                string              `json:"release"`
	GeneratedAt            time.Time           `json:"generated_at"`
	APIClock               rdClockSpan         `json:"api_clock"`
	Host                   rdHost              `json:"host"`
	AdminPassword          string              `json:"admin_password"`
	PreviousAdminPassword  string              `json:"previous_admin_password"`
	Tokens                 []rdToken           `json:"tokens"`
	ServiceTokenFile       string              `json:"service_token_file"`
	Revisions              rdRevisions         `json:"revisions"`
	Runs                   []rdRun             `json:"runs"`
	Captures               []string            `json:"captures"`
	Idempotency            rdIdempotency       `json:"idempotency"`
	AuditLastID            string              `json:"audit_last_id"`
	Generation             string              `json:"generation"`
	TestCASHA256           string              `json:"test_ca_sha256"`
	UnknownCASHA256        string              `json:"unknown_ca_sha256"`
	HTTPSCertificateSHA256 string              `json:"https_certificate_sha256"`
	WireGuard              map[string]string   `json:"wireguard"`
	WireGuardExports       []rdExport          `json:"wireguard_exports"`
	ExportOnceExported     []string            `json:"export_once_exported"`
	Networks               map[string]string   `json:"networks"`
	Problems               []string            `json:"problems"`
	ObjectIDs              map[string][]string `json:"object_ids"`
	Overlays               []rdOverlay         `json:"overlays"`
	OverlayLeases          []rdLease           `json:"overlay_leases"`
	AuditExport            rdAuditExport       `json:"audit_export"`
}

// rdAuditExport is the export of the audit log the generator made (GET /audit/export with Path, from v1.2.0 on): its
// body is expected/<File>. Path names an end (until) before which only the generator wrote, so that the reopen, which
// writes later entries, exports the same lines again.
type rdAuditExport struct {
	Path string `json:"path"`
	File string `json:"file"`
}

// rdLease is a lease the harness's DHCP server reports while the overlays are made.
type rdLease struct {
	Network  string `json:"network"`
	IP       string `json:"ip"`
	MAC      string `json:"mac"`
	Hostname string `json:"hostname"`
}

// rdOverlay is an overlay the generator made for a while (POST /overlays with Body), what it is, and the id the release
// gave it (which its compiled output names).
type rdOverlay struct {
	Name string          `json:"name"`
	Body json.RawMessage `json:"body"`
	ID   string          `json:"id"`
}

type rdClockSpan struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type rdToken struct {
	Name      string `json:"name"`
	ID        string `json:"id"`
	Scope     string `json:"scope"`
	Value     string `json:"value"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Revoked   bool   `json:"revoked"`
}

type rdRevisions struct {
	Active        int64          `json:"active"`
	LastKnownGood int64          `json:"last_known_good"`
	NextID        int64          `json:"next_id"`
	Discarded     []int64        `json:"discarded"`
	History       []rdRevisionAt `json:"history"`
}

type rdRevisionAt struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

type rdRun struct {
	ID       string `json:"id"`
	Scenario string `json:"scenario"`
	Status   string `json:"status"`
}

type rdIdempotency struct {
	Key        string `json:"key"`
	Path       string `json:"path"`
	BodyFile   string `json:"body_file"`
	BodySHA256 string `json:"body_sha256"`
	IfMatch    string `json:"if_match"`
	Revision   int64  `json:"revision"`
	Token      string `json:"token"`
}

// rdExport is a WireGuard export the reopen asks for again: the path, and the file of expected/ with what the
// release answered (a body for a 200, else a JSON {status, code}).
type rdExport struct {
	Path   string `json:"path"`
	Status int    `json:"status"`
	File   string `json:"file"`
}

func TestWriteTheReleaseData(t *testing.T) {
	out := os.Getenv("CHAOSGW_RELEASEDATA_OUT")
	if out == "" {
		t.Skip("CHAOSGW_RELEASEDATA_OUT is not set: tools/releasedata/generate.sh runs this generator")
	}
	labFile := os.Getenv("CHAOSGW_RELEASEDATA_LAB")
	if labFile == "" {
		t.Fatal("CHAOSGW_RELEASEDATA_LAB names no lab")
	}
	data := filepath.Join(out, "data")
	exp := filepath.Join(out, "expected")
	for _, d := range []string{data, exp} {
		if entries, err := os.ReadDir(d); err == nil && len(entries) > 0 {
			t.Fatalf("%s is not empty: the release data is written into a fresh directory", d)
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	start := time.Now().UTC().Truncate(time.Second)
	clk := clock.NewFake(start)
	m := rdManifest{Release: rdRelease, GeneratedAt: start, AdminPassword: rdNewPassword, PreviousAdminPassword: adminPassword,
		WireGuard: map[string]string{}, Networks: map[string]string{}, ObjectIDs: map[string][]string{}}
	m.APIClock.Start = start

	g := newGW(t, func(o *options) { o.root = data; o.apiClock = clk; o.serviceNS = rdServiceNS })
	g.k.ServiceNamespace(rdServiceNS)

	// the simulated host, before anything of the gateway is on it: the reopen checks that its harness has the same
	snap, err := g.e.Barrier(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hostJSON, _ := json.Marshal(snap.Host)

	// revision 1: the lab, through the setup wizard's call, confirmed
	raw, err := os.ReadFile(labFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := domain.DecodeConfiguration(raw, domain.FormatYAML)
	if err != nil {
		t.Fatalf("the lab is not a configuration of %s: %v", rdRelease, err)
	}
	cfgJSON, _ := json.Marshal(cfg)
	var lab map[string]any
	_ = json.Unmarshal(cfgJSON, &lab)
	g.finishSetupWith(map[string]any{"admin_password": adminPassword, "configuration": lab})
	setupToken := g.token
	rdLastApplyOK(t, g, 1)
	// the DNS service's configuration of a network with a domain waits for the first observation of the devices after the
	// start, at most dnsHoldBack (10 s); the harness observes only when asked, and the data is of a gateway that has not
	// observed its devices (as the reopen's, which compares with it): the API's clock moves past the wait
	clk.Advance(11 * time.Second)
	// the names of the gateway's own HTTPS certificate, which the harness makes
	var ownNames []string
	for _, n := range g.do("GET", "/system/certificate", nil, nil, nil).json(t)["dns_names"].([]any) {
		ownNames = append(ownNames, n.(string))
	}
	if m.Host, err = rdHostOf(hostJSON, rdServiceNS, ownNames); err != nil {
		t.Fatal(err)
	}

	// the tokens of the three scopes a user makes, two that expire, one that is revoked; the full one makes every
	// later request, so that the idempotency key below belongs to a token the manifest has
	tokens := map[string]rdToken{}
	for _, tk := range []struct {
		name, scope, expiresIn string
		revoke                 bool
	}{{"rd-read", "read", "", false}, {"rd-overlays", "overlays", "", false}, {"rd-full", "full", "", false},
		{"rd-expiring", "read", "87600h", false}, {"rd-expiring-overlays", "overlays", "43800h", false}, {"rd-revoked", "read", "", true}} {
		body := map[string]any{"name": tk.name, "scope": tk.scope}
		if tk.expiresIn != "" {
			body["expires_in"] = tk.expiresIn
		}
		r := g.do("POST", "/auth/tokens", body, nil, nil)
		if r.Status != 201 {
			t.Fatalf("POST /auth/tokens %s: %d %s", tk.name, r.Status, r.Body)
		}
		j := r.json(t)
		tok := rdToken{Name: tk.name, ID: rdString(j, "id"), Scope: tk.scope, Value: rdString(j, "token")}
		if e, ok := j["expires_at"].(string); ok {
			tok.ExpiresAt = e
		}
		if tok.ID == "" || tok.Value == "" {
			t.Fatalf("POST /auth/tokens %s: no id or value in %s", tk.name, r.Body)
		}
		if tk.revoke {
			if r := g.do("DELETE", "/auth/tokens/"+tok.ID, nil, nil, nil); r.Status != 204 {
				t.Fatalf("revoking %s: %d %s", tk.name, r.Status, r.Body)
			}
			tok.Revoked = true
		}
		tokens[tk.name] = tok
	}
	g.token = tokens["rd-full"].Value

	// the token of the service containers, where the daemon keeps it (/var/lib/chaosgw/service/token)
	serviceFile := filepath.Join(data, "service", "token")
	if err := g.au.EnsureServiceToken(serviceFile); err != nil {
		t.Fatal(err)
	}
	m.ServiceTokenFile = "service/token"

	// revision 2: devices (esp32-42 trusts the test CA and has a dns_name of its own, Camera_Hall a name in IoT's domain
	// derived from its name, bench-pc none: Bench has no domain), a group, two access rules whose order matters (esp32-42
	// may use DNS over TLS, the rest of IoT may not: the allow has to come first), two port forwards (one from the uplink to
	// esp32-42, one from the management side to Camera_Hall, whose interface carries a tc tree from v1.2.0 on, M35b); and
	// rA, applied with revision 1, renamed (its derived name in hub.test follows, its key stays)
	r2 := rdPatch(t, g, "rd: the devices of the lab", map[string]any{
		"networks": map[string]any{rdHub: map[string]any{"clients": map[string]any{rdClientA: map[string]any{"name": rdRenamedA}}}},
		"devices": map[string]any{
			rdEsp: map[string]any{"name": "esp32-42", "network": "IoT", "identifiers": map[string]any{"macs": []any{"24:0a:c4:00:00:42"}},
				"fixed_ip": rdEspAddr, "labels": []any{"sensor"}, "trusts_test_ca": true, "dns_name": "esp-kitchen"},
			rdCamera: map[string]any{"name": "Camera_Hall", "network": "IoT", "identifiers": map[string]any{"macs": []any{"9c:8e:cd:00:00:43"}},
				"fixed_ip": "10.10.0.43", "labels": []any{"camera"}},
			rdBenchPC: map[string]any{"name": "bench-pc", "network": "Bench", "identifiers": map[string]any{"macs": []any{"3c:52:82:00:00:07"}}},
			rdLabHost: map[string]any{"name": "lab-host", "identifiers": map[string]any{"ipv4": []any{"10.50.0.10"}}},
		},
		"groups": map[string]any{
			"3f4a5b6c-7d8e-4f9a-8b1c-2d3e4f5a6b7c": map[string]any{"name": "sensors", "members": []any{"esp32-42", "Camera_Hall"}},
			"4a5b6c7d-8e9f-4a0b-9c2d-3e4f5a6b7c8d": map[string]any{"name": "bench", "members": []any{"bench-pc", "lab-host"}},
		},
		"access_rules": map[string]any{
			rdRuleEspDoT: map[string]any{"name": "esp-dot", "source": map[string]any{"device": "esp32-42"}, "action": "allow", "protocol": "tcp", "ports": []any{853}},
			rdRuleNoDot:  map[string]any{"name": "no-dot", "source": map[string]any{"network": "IoT"}, "action": "reject", "protocol": "tcp", "ports": []any{853}},
		},
		"access_rule_order": []any{rdRuleEspDoT, rdRuleNoDot},
		"port_forwards": map[string]any{
			"6d7e8f9a-0b1c-4d2e-8f3a-4b5c6d7e8f9a": map[string]any{"name": "esp-web", "protocol": "tcp", "entry": "uplink", "external_port": 8080,
				"target": map[string]any{"device": "esp32-42"}, "target_port": 80},
			rdCamForward: map[string]any{"name": "cam-rtsp", "description": "the camera's stream for the admin network", "protocol": "tcp",
				"entry": "management", "external_port": 8554, "target": map[string]any{"device": "Camera_Hall"}, "target_port": 554},
		},
	})
	rdApplyActive(t, g, r2)

	// revision 3: the faults of the example (a hostname destination and a tunnel among them), two faults of Camera_Hall that
	// apply to the connections of its forward from the management side (M35b: an impairment on the target port, slower
	// toward the device, and an MTU fault of the mode icmp toward the management subnet, the peers of that forward), four
	// profiles (with a DNS and a TLS part, and two with a time part, one that shapes the time and one that answers with a
	// kiss-o'-death for one server name: v1.2.0 stores those families only in a profile or a scenario, D31, M34), a probe
	r3 := rdPatch(t, g, "rd: faults, a profile and a probe", map[string]any{
		"faults": map[string]any{
			"7d8e9f0a-1b2c-4d3e-8f5a-6b7c8d9e0f1a": map[string]any{"name": "iot-latency", "source": map[string]any{"network": "IoT"}, "latency": "100ms"},
			"8e9f0a1b-2c3d-4e4f-9a6b-7c8d9e0f1a2b": map[string]any{"name": "esp-latency", "source": map[string]any{"device": "esp32-42"},
				"upload": map[string]any{"latency": "20ms"}, "download": map[string]any{"latency": "20ms", "loss": "0.5%"}},
			"9f0a1b2c-3d4e-4f5a-8b7c-8d9e0f1a2b3c": map[string]any{"name": "lossy-range", "source": map[string]any{"global": true},
				"destination": map[string]any{"cidr": "203.0.113.0/24"}, "loss": "10%"},
			"0a1b2c3d-4e5f-4a6b-9c8d-9e0f1a2b3c4e": map[string]any{"name": "small-mtu", "family": "mtu", "source": map[string]any{"device": "esp32-42"},
				"destination": map[string]any{"hostname": "broker.example.com"}, "mtu": map[string]any{"size": 1200, "mode": "mss_clamp"}},
			"1b2c3d4e-5f6a-4b7c-8d9e-0f1a2b3c4d5f": map[string]any{"name": "bad-wan-site-b", "family": "tunnel", "tunnel": map[string]any{"link": "site-b"},
				"latency": "70ms", "jitter": "10ms"},
			"2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d70": map[string]any{"name": "cam-stream-lossy", "source": map[string]any{"device": "Camera_Hall"},
				"protocol": "tcp", "ports": []any{554}, "upload": map[string]any{"loss": "1%"}, "download": map[string]any{"latency": "150ms"}},
			"3c4d5e6f-7a8b-4c9d-8e0f-2a3b4c5d6e81": map[string]any{"name": "cam-admin-mtu", "family": "mtu", "source": map[string]any{"device": "Camera_Hall"},
				"destination": map[string]any{"cidr": "192.168.56.0/24"}, "mtu": map[string]any{"size": 1280, "mode": "icmp"}},
		},
		"profiles": map[string]any{
			"2c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e60": map[string]any{"name": "slow-dns-lte", "description": "LTE with slow DNS answers",
				"parts": map[string]any{"impairment": map[string]any{"latency": "50ms", "jitter": "10ms", "loss": "0.1%"},
					"dns": map[string]any{"action": "delay", "delay": "800ms"}}},
			"6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9e": map[string]any{"name": "cloud-broken", "description": "the broker's name does not resolve, its TLS is untrusted",
				"parts": map[string]any{"dns": map[string]any{"action": "nxdomain", "names": []any{"broker.example.com"}},
					"tls": map[string]any{"case": "untrusted_ca", "sni": []any{"broker.example.com"}, "ports": []any{8883}}}},
			"4f5a6b7c-8d9e-4f0a-9b1c-2d3e4f5a6b72": map[string]any{"name": "clock-in-2038", "description": "the end of a 32-bit time_t, on a clock that runs fast",
				"parts": map[string]any{"time": map[string]any{"absolute": "2038-01-19T03:14:00Z", "skew_ppm": 250},
					"impairment": map[string]any{"latency": "30ms"}}},
			"5a6b7c8d-9e0f-4a1b-8c2d-3e4f5a6b7c84": map[string]any{"name": "ntp-refused", "description": "the NTP pool tells the device to go away",
				"parts": map[string]any{"time": map[string]any{"answer": "kiss_of_death", "kiss_code": "DENY",
					"destination": map[string]any{"hostname": "pool.ntp.org"}}}},
		},
		"probes": map[string]any{
			"5b6c7d8e-9f0a-4b1c-8d3e-4f5a6b7c8d9e": map[string]any{"name": "probe-iot", "network": "IoT"},
		},
	})
	rdApplyActive(t, g, r3)

	// revision 4: the whole document with an Idempotency-Key (where v1.2.0 takes one): three stored scenarios (the second,
	// never run, with a step of every family v1.2.0 keeps only as an overlay and the TLS and DNS checks, and the time
	// fields the run of the third does not use: an answer with its kiss code, a leap, a destination, ports and a port
	// range, a profile with a time part for one server name; the third, run
	// later, with the waits for an NTP query, a time step, a profile with a time part, a removal and the NTP check) and
	// settings: the retention of the audit log, which v1.2.0 applies (half a year: not the default, and far longer than an
	// entry of the data has to live, as the reopen sets the audit log's clock to an hour after the data was written), and
	// the deprecated retention of the events, which v1.2.0 still accepts
	active := g.do("GET", "/revisions/active", nil, nil, nil)
	if active.Status != 200 {
		t.Fatalf("GET /revisions/active: %d %s", active.Status, active.Body)
	}
	doc, _ := active.json(t)["configuration"].(map[string]any)
	if doc == nil {
		t.Fatalf("GET /revisions/active has no configuration: %s", active.Body)
	}
	doc["scenarios"] = map[string]any{rdScenario: map[string]any{
		"name": "lab-outage", "description": "esp32-42 slows down for five seconds",
		"target": map[string]any{"device": "esp32-42"}, "preconditions": map[string]any{"skip": []any{"target_online"}},
		"steps": []any{
			map[string]any{"id": "slow", "at": "0s", "fault": map[string]any{"latency": "200ms"}},
			map[string]any{"id": "restore", "at": "5s", "restore": true},
		},
	}, rdScenario2: map[string]any{
		"name": "cloud-trouble", "description": "bench-pc loses its cloud step by step",
		"target": map[string]any{"device": "bench-pc"},
		"steps": []any{
			map[string]any{"id": "slow-dns", "at": "0s", "dns": map[string]any{"action": "delay", "delay": "2s", "names": []any{"*.example.com"}}},
			map[string]any{"id": "expired", "at": "1s", "tls": map[string]any{"case": "expired", "ports": []any{443}}},
			map[string]any{"id": "short-lease", "at": "2s", "dhcp": map[string]any{"action": "short_lease", "lease_time": "60s"}},
			map[string]any{"id": "broken", "at": "3s", "profile": "cloud-broken"},
			map[string]any{"id": "rate", "at": "4s", "time": map[string]any{"answer": "kiss_of_death", "kiss_code": "RATE",
				"protocol": "udp", "port_ranges": []any{map[string]any{"from": 4120, "to": 4130}}}},
			map[string]any{"id": "leap", "at": "5s", "time": map[string]any{"leap": "delete", "skew_ppm": -1000000,
				"destination": map[string]any{"hostname": "time.example.com"}, "ports": []any{123, 4123}}},
			map[string]any{"id": "refused", "at": "6s", "profile": "ntp-refused"},
			map[string]any{"id": "restore", "at": "10s", "restore": true},
		},
		"checks": []any{
			map[string]any{"name": "asks-dns", "dns_query_seen": map[string]any{"name": "broker.example.com"}, "window": map[string]any{"from": "slow-dns", "within": "8s"}},
			map[string]any{"name": "rejects-expired", "tls_rejected": map[string]any{"protocol": "tcp", "ports": []any{443}}, "window": map[string]any{"from": "expired", "until": "restore"}},
		},
	}, rdScenarioTime: map[string]any{
		"name": "stale-clock", "description": "esp32-42's clock is 400 days ahead, then in 2038",
		"target": map[string]any{"device": "esp32-42"}, "preconditions": map[string]any{"skip": []any{"target_online"}},
		"steps": []any{
			map[string]any{"id": "ntp-up", "at": "0s", "wait": map[string]any{"for": "ntp_query_seen", "timeout": "60s"}},
			map[string]any{"id": "ahead", "at": "1s", "time": map[string]any{"offset": "+400d"}},
			map[string]any{"id": "polled", "at": "2s", "wait": map[string]any{"for": "ntp_query_seen", "timeout": "60s"}},
			map[string]any{"id": "back", "at": "3s", "remove": "ahead"},
			map[string]any{"id": "y2038", "at": "4s", "profile": "clock-in-2038"},
			map[string]any{"id": "restore", "at": "6s", "restore": true},
		},
		"checks": []any{
			map[string]any{"name": "asks-ntp", "ntp_queried": map[string]any{}, "window": map[string]any{"from": "ahead", "until": "back"}},
		},
	}}
	doc["settings"] = map[string]any{"commit_confirm_timeout": "60s", "class_limit_per_interface": 1000,
		"retention": map[string]any{"audit": "4380h", "events": "72h"}}
	body4, _ := json.Marshal(doc)
	idemPath := "/revisions?message=" + url.QueryEscape("rd: a stored scenario and the settings")
	idem := map[string]string{"If-Match": `"` + itoa(g.activeID()) + `"`, "Idempotency-Key": rdIdempotencyKey}
	c4 := g.do("POST", idemPath, body4, idem, nil)
	if c4.Status != 201 {
		t.Fatalf("POST /revisions with the whole document: %d %s", c4.Status, c4.Body)
	}
	r4 := int64(c4.json(t)["id"].(float64))
	rdWrite(t, exp, "idempotency/body.json", body4)
	rdWrite(t, exp, "idempotency/response.json", c4.Body)
	sum := sha256.Sum256(body4)
	m.Idempotency = rdIdempotency{Key: rdIdempotencyKey, Path: idemPath, BodyFile: "idempotency/body.json", BodySHA256: hex.EncodeToString(sum[:]),
		IfMatch: idem["If-Match"], Revision: r4, Token: "rd-full"}
	rdApplyActive(t, g, r4)
	// the time fault is the schema v1.1.0 added to what is stored: every field of it is in a stored time part, so that a
	// later build that drops or renames one meets it in this data (overlays are not stored, they do not count)
	if missing := rdTimeFieldsNotStored(doc); len(missing) > 0 {
		t.Fatalf("no stored profile or scenario of the release data has these fields of a time fault: %v", missing)
	}

	// a run of the stored scenario with a lease, renewed once while it runs (run.renew), to its end
	run := g.postRun(map[string]any{"scenario": "lab-outage", "lease": "60s"}, "")
	if run.Status != 201 && run.Status != 202 {
		t.Fatalf("POST /runs: %d %s", run.Status, run.Body)
	}
	runID := rdString(run.json(t), "id")
	g.waitRun(runID, "running")
	if r := g.do("POST", "/runs/"+runID+"/renew", nil, nil, nil); r.Status != 200 {
		t.Fatalf("POST /runs/%s/renew: %d %s", runID, r.Status, r.Body)
	}
	clk.Advance(5 * time.Second)
	final := g.waitRun(runID, "passed")
	m.Runs = append(m.Runs, rdRun{ID: runID, Scenario: "lab-outage", Status: rdString(final, "status")})
	for _, f := range []string{"report.json", "report.xml", "events"} {
		r := g.do("GET", "/runs/"+runID+"/"+f, nil, nil, nil)
		if r.Status != 200 {
			t.Fatalf("GET /runs/%s/%s: %d %s", runID, f, r.Status, r.Body)
		}
		rdWrite(t, exp, "runs/"+runID+"/"+f, r.Body)
	}

	// revision 5: the management access grows; it waits for its confirmation and is confirmed
	r5 := rdPatch(t, g, "rd: a second admin network", map[string]any{
		"management": map[string]any{"allowed_sources": []any{"192.168.56.0/24", "192.168.57.0/24"}}})
	if a := g.apply(r5); a.Status != 200 || a.json(t)["status"] != "pending_confirm" {
		t.Fatalf("applying revision %d: %d %s (a change of the management access waits for its confirmation)", r5, a.Status, a.Body)
	}
	if c := g.do("POST", "/revisions/"+itoa(r5)+"/confirm", nil, nil, nil); c.Status != 200 {
		t.Fatalf("confirming %d: %d %s", r5, c.Status, c.Body)
	}
	rdLastApplyOK(t, g, r5)

	// revision 6: another change of the management access, rolled back while it waits
	r6 := rdPatch(t, g, "rd: a change that is rolled back", map[string]any{
		"management": map[string]any{"allowed_sources": []any{"192.168.56.0/24", "192.168.58.0/24"}}})
	if a := g.apply(r6); a.Status != 200 || a.json(t)["status"] != "pending_confirm" {
		t.Fatalf("applying revision %d: %d %s", r6, a.Status, a.Body)
	}
	if rb := g.do("POST", "/revisions/"+itoa(r6)+"/rollback", nil, nil, nil); rb.Status != 200 {
		t.Fatalf("rolling %d back: %d %s", r6, rb.Status, rb.Body)
	}
	rdLastApply(t, g, r5, "rolled_back")

	// revision 7: a candidate that is discarded (its id is never handed out again)
	r7 := rdPatch(t, g, "rd: discarded", map[string]any{
		"uplink": map[string]any{"gateway": "203.0.113.11"}})
	if d := g.do("DELETE", "/revisions/"+itoa(r7), nil, nil, nil); d.Status != 204 {
		t.Fatalf("discarding %d: %d %s", r7, d.Status, d.Body)
	}
	m.Revisions.Discarded = []int64{r7}

	// revision 8: a candidate that stays one
	r8 := rdPatch(t, g, "rd: a candidate", map[string]any{
		"networks": map[string]any{rdBench: map[string]any{"name": "Bench-2"}}})
	_ = r8

	// a capture of IoT, stopped
	c := g.do("POST", "/captures", map[string]any{"name": "rd-capture", "scope": map[string]any{"network": "IoT"}}, nil, nil)
	if c.Status != 201 {
		t.Fatalf("POST /captures: %d %s", c.Status, c.Body)
	}
	capID := rdString(c.json(t), "id")
	if s := g.do("POST", "/captures/"+capID+"/stop", nil, nil, nil); s.Status != 200 {
		t.Fatalf("stopping the capture: %d %s", s.Status, s.Body)
	}
	eventuallyTrue(t, "the capture ends", func() bool {
		st := rdString(g.do("GET", "/captures/"+capID, nil, nil, nil).json(t), "status")
		return st != "running" && st != "stopping" && st != "starting"
	})
	rdSave(t, g, exp, "captures/"+capID+".json", "/captures/"+capID)
	m.Captures = []string{capID}

	// the HTTPS certificate a user installed (ten years, so that it is valid whenever the test runs)
	cert := newCert(t, certSpec{dns: []string{rdTLSName}, notAfter: start.AddDate(10, 0, 0), caNotAfter: start.AddDate(10, 0, 0)})
	if r := put(g, cert); r.Status != 200 {
		t.Fatalf("PUT /system/certificate: %d %s", r.Status, r.Body)
	}
	m.HTTPSCertificateSHA256 = fingerprint(cert.der)
	rdSave(t, g, exp, "certificate.json", "/system/certificate")

	// the WireGuard exports: every generated client, rD twice (export_once: the second has no private key), the link
	m.ExportOnceExported = []string{rdClientD}
	for _, e := range []struct{ path, file string }{
		{"/networks/" + rdHub + "/clients/" + rdClientA + "/export", "wireguard/lab-hub-rA.conf"},
		{"/networks/" + rdAdminHub + "/clients/" + rdLaptop + "/export", "wireguard/admin-laptop.conf"},
		{"/networks/" + rdHub + "/clients/" + rdClientD + "/export", "wireguard/lab-hub-rD.conf"},
		{"/networks/" + rdHub + "/clients/" + rdClientD + "/export", "wireguard/lab-hub-rD.second.conf"},
		{"/networks/" + rdSiteB + "/export?format=conf", "wireguard/site-b.conf"},
		{"/networks/" + rdSiteB + "/export?format=bird", "wireguard/site-b.bird"},
	} {
		r := g.do("GET", e.path, nil, nil, nil)
		body := r.Body
		if r.Status != 200 {
			body, _ = json.Marshal(map[string]any{"status": r.Status, "code": rdCode(r)})
			if !strings.HasSuffix(e.file, ".json") {
				e.file += ".json"
			}
		}
		rdWrite(t, exp, e.file, body)
		m.WireGuardExports = append(m.WireGuardExports, rdExport{Path: e.path, Status: r.Status, File: e.file})
	}
	// export_once: the second export has no private key any more, only its placeholder
	if second, err := os.ReadFile(filepath.Join(exp, "wireguard", "lab-hub-rD.second.conf")); err != nil || !strings.Contains(string(second), "PrivateKey = <") {
		t.Fatalf("the second export of rD (export_once) still has a private key: %v %s", err, second)
	}

	// the password a user changed; the first one no longer logs in
	if r := g.do("POST", "/auth/password", map[string]any{"current": adminPassword, "new": rdNewPassword}, nil, nil); r.Status != 204 && r.Status != 200 {
		t.Fatalf("POST /auth/password: %d %s", r.Status, r.Body)
	}
	// the harness hashes with a test cost (auth.FastHashParams); a gateway with the release's own (auth.DefaultHashParams).
	// The password is set again as `chaosgw admin reset-password` of the release sets it, so that the stored hash has the
	// cost of a real installation and the reopen, whose harness is configured with the test cost, verifies it with the
	// parameters the hash carries
	admin, err := auth.Open(g.authDir(), auth.WithHashParams(auth.DefaultHashParams))
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.ResetPassword(rdNewPassword); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute) // newer than what the running API has seen
	_ = os.Chtimes(filepath.Join(g.authDir(), "auth.json"), later, later)
	if raw, err := os.ReadFile(filepath.Join(g.authDir(), "auth.json")); err != nil || !strings.Contains(string(raw), rdDefaultCost) {
		t.Fatalf("the password hash is not of the release's own cost (%s): %v %s", rdDefaultCost, err, raw)
	}
	if r := g.do("POST", "/auth/login", map[string]any{"password": rdNewPassword}, map[string]string{"Authorization": ""}, nil); r.Status != 200 && r.Status != 204 {
		t.Fatalf("the password of the release does not log in: %d %s", r.Status, r.Body)
	}
	if r := g.do("POST", "/auth/login", map[string]any{"password": adminPassword}, map[string]string{"Authorization": ""}, nil); r.Status != 401 {
		t.Fatalf("the previous password still logs in: %d %s", r.Status, r.Body)
	}

	// what the release serves from this data
	if _, err := g.e.Barrier(ctx); err != nil {
		t.Fatal(err)
	}
	state := rdSave(t, g, exp, "state.json", "/state")
	if state["safe_mode"] != false || state["active_revision"] != float64(r5) {
		t.Fatalf("the gateway is not where the release data needs it: %v", state)
	}
	revs := rdSave(t, g, exp, "revisions.json", "/revisions")
	for _, it := range revs["items"].([]any) {
		rv := it.(map[string]any)
		id := int64(rv["id"].(float64))
		m.Revisions.History = append(m.Revisions.History, rdRevisionAt{ID: id, Status: rdString(rv, "status")})
		rdSave(t, g, exp, "revisions/"+itoa(id)+".json", "/revisions/"+itoa(id))
	}
	m.Revisions.Active = r5
	if lkg, ok := state["last_known_good"].(float64); ok {
		m.Revisions.LastKnownGood = int64(lkg)
	}
	rdSaveRaw(t, g, exp, "active.yaml", "/revisions/"+itoa(r5)+"/export?format=yaml")
	rdSaveRaw(t, g, exp, "active-secrets.json", "/revisions/"+itoa(r5)+"/export?format=json&include_secrets=true")
	for _, p := range []string{"networks", "devices", "groups", "rules", "port-forwards", "faults", "profiles", "scenarios", "probes"} {
		l := rdSave(t, g, exp, "views/"+p+".json", "/"+p)
		var ids []string
		if items, ok := l["items"].([]any); ok {
			for _, it := range items {
				if id := rdString(it.(map[string]any), "id"); id != "" {
					ids = append(ids, id)
				}
			}
		}
		m.ObjectIDs[p] = ids
	}
	for _, n := range []string{rdIoT, rdBench, rdHub, rdAdminHub, rdSiteB} {
		nw := rdSave(t, g, exp, "networks/"+n+".json", "/networks/"+n)
		conf, _ := nw["config"].(map[string]any)
		status, _ := nw["status"].(map[string]any)
		if conf == nil || status == nil {
			t.Fatalf("GET /networks/%s has no config or status: %v", n, nw)
		}
		// the public keys of the interface and of every client (generated ones are in the configuration too)
		if pk := rdString(status, "public_key"); pk != "" {
			m.WireGuard[n] = pk
		}
		if clients, ok := conf["clients"].(map[string]any); ok {
			for id, c := range clients {
				if key, ok := c.(map[string]any)["key"].(map[string]any); ok && rdString(key, "public_key") != "" {
					m.WireGuard[id] = rdString(key, "public_key")
				}
			}
		}
		m.Networks[rdString(conf, "name")] = n
	}
	ca := rdSaveRaw(t, g, exp, "tls-ca.pem", "/tls/ca")
	m.TestCASHA256 = rdPEMSHA256(t, ca)
	unknown, err := os.ReadFile(filepath.Join(data, "tlsca", "unknown-ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	m.UnknownCASHA256 = rdPEMSHA256(t, unknown)

	// the compiled output of the active revision: the kernel as the apply left it, and the engine's own compile
	pv := rdCompiled(t, g, serviceFile, r5, exp, "")
	// the problems the release reported about the active revision (the reopen compares this build's with them)
	m.Problems = []string{}
	for _, p := range pv.Target.Problems {
		m.Problems = append(m.Problems, string(p.Severity)+" "+p.Code+": "+p.Message)
	}

	// the faults v1.2.0 keeps only as overlays (D31: DNS faults, TLS cases, DHCP actions, profile activations; M34: time
	// faults; a restart drops them, so no upgrade carries one): the stored profile with a DNS and a TLS part, activated on
	// the device that trusts the test CA, the one with a time part on Camera_Hall, and overlays of these families: a time
	// fault of esp32-42 (IoT, whose time service is on), one of bench-pc for one server (Bench, whose time service is off:
	// the fault redirects all the same, to a port of its own). What the release compiled with them is in
	// expected/overlays/; the reopen makes the same overlays with the newer build and compares what they change.
	// The devices have leases meanwhile (a TLS case or a profile acts on a device the gateway has seen); the leases and the
	// overlays are removed again before the data is closed: a gateway that stops leaves no overlay, and the harness keeps
	// no lease.
	// an overlay with a lease, renewed once (overlay.renew) and removed: it is no fault the reopen makes again
	lo := g.do("POST", "/overlays", map[string]any{"target": map[string]any{"device": "bench-pc"}, "fault": map[string]any{"latency": "10ms"}, "lease": "60s"}, nil, nil)
	if lo.Status != 201 {
		t.Fatalf("POST /overlays with a lease: %d %s", lo.Status, lo.Body)
	}
	leased := rdString(lo.json(t), "id")
	if r := g.do("POST", "/overlays/"+leased+"/renew", nil, nil, nil); r.Status != 200 {
		t.Fatalf("POST /overlays/%s/renew: %d %s", leased, r.Status, r.Body)
	}
	if r := g.do("DELETE", "/overlays/"+leased, nil, nil, nil); r.Status != 204 {
		t.Fatalf("DELETE /overlays/%s: %d %s", leased, r.Status, r.Body)
	}

	m.OverlayLeases = []rdLease{
		{Network: rdIoT, IP: "10.10.0.42", MAC: "24:0a:c4:00:00:42", Hostname: "esp32-42"},
		{Network: rdBench, IP: "10.20.0.150", MAC: "3c:52:82:00:00:07", Hostname: "bench-pc"},
		{Network: rdIoT, IP: "10.10.0.43", MAC: "9c:8e:cd:00:00:43", Hostname: "Camera_Hall"},
	}
	subnets := map[string]int{}
	for sid, n := range g.e.Snapshot().KeaNetworks {
		subnets[n] = sid
	}
	var leases []kea.Lease
	for _, l := range m.OverlayLeases {
		if subnets[l.Network] == 0 {
			t.Fatalf("the network %s has no Kea subnet: %v", l.Network, subnets)
		}
		leases = append(leases, kea.Lease{IP: l.IP, MAC: l.MAC, Hostname: l.Hostname, SubnetID: subnets[l.Network], ValidLft: 3600, CLTT: clk.Now().Unix()})
	}
	g.dhcp.set(leases...)
	g.observe()
	m.Overlays = []rdOverlay{
		{Name: "the profile cloud-broken on esp32-42", Body: json.RawMessage(`{"target":{"device":"esp32-42"},"profile":"cloud-broken"}`)},
		{Name: "a DNS fault of IoT", Body: json.RawMessage(`{"target":{"network":"IoT"},"dns":{"action":"wrong_answer","names":["time.example.com"],"answers":["10.10.0.9"]}}`)},
		{Name: "a TLS case of bench-pc", Body: json.RawMessage(`{"target":{"device":"bench-pc"},"tls":{"case":"expired","ports":[443]}}`)},
		{Name: "the DHCP options of Bench", Body: json.RawMessage(`{"target":{"network":"Bench"},"dhcp":{"action":"set_options","options":{"domain":"other.test"}}}`)},
		{Name: "a short lease of bench-pc", Body: json.RawMessage(`{"target":{"device":"bench-pc"},"dhcp":{"action":"short_lease","lease_time":"30s"}}`)},
		{Name: "the profile clock-in-2038 on Camera_Hall", Body: json.RawMessage(`{"target":{"device":"Camera_Hall"},"profile":"clock-in-2038"}`)},
		{Name: "a time fault of esp32-42", Body: json.RawMessage(`{"target":{"device":"esp32-42"},"time":{"offset":"-2h","skew_ppm":500}}`)},
		{Name: "a time fault of bench-pc for one server", Body: json.RawMessage(`{"target":{"device":"bench-pc"},"time":{"leap":"insert","destination":{"cidr":"203.0.113.123/32"}}}`)},
	}
	for i, o := range m.Overlays {
		r := g.do("POST", "/overlays", []byte(o.Body), map[string]string{"Content-Type": "application/json"}, nil)
		if r.Status != 201 {
			t.Fatalf("POST /overlays (%s): %d %s", o.Name, r.Status, r.Body)
		}
		m.Overlays[i].ID = rdString(r.json(t), "id")
	}
	if _, err := g.e.Barrier(ctx); err != nil {
		t.Fatal(err)
	}
	ovs := g.do("GET", "/overlays", nil, nil, nil).json(t)["items"].([]any)
	for _, it := range ovs {
		if st := rdString(it.(map[string]any), "state"); st != "effective" {
			t.Fatalf("an overlay of the release data is %s, not effective: %v", st, it)
		}
	}
	if len(ovs) != len(m.Overlays) {
		t.Fatalf("%d overlays, %d made: %v", len(ovs), len(m.Overlays), ovs)
	}
	rdCompiled(t, g, serviceFile, r5, exp, "overlays/")
	for _, o := range m.Overlays {
		if r := g.do("DELETE", "/overlays/"+o.ID, nil, nil, nil); r.Status != 204 {
			t.Fatalf("DELETE /overlays/%s: %d %s", o.ID, r.Status, r.Body)
		}
	}

	// a run of the stored time scenario, to its end, while esp32-42 has its lease (the queries of the NTP server are
	// told by the address of the device); then the leases go, and the runs are what the release lists
	m.Runs = append(m.Runs, rdTimeRun(t, g, clk, serviceFile, exp))
	g.dhcp.set()
	g.observe()
	rdSave(t, g, exp, "runs.json", "/runs")

	m.Tokens = []rdToken{{Name: "test-full", Scope: "full", Value: setupToken}}
	for _, n := range []string{"rd-read", "rd-overlays", "rd-full", "rd-expiring", "rd-expiring-overlays", "rd-revoked"} {
		m.Tokens = append(m.Tokens, tokens[n])
	}
	for _, tk := range g.do("GET", "/auth/tokens", nil, nil, nil).json(t)["items"].([]any) {
		if tm := tk.(map[string]any); tm["name"] == "test-full" {
			m.Tokens[0].ID = rdString(tm, "id")
		}
	}
	m.APIClock.End = clk.Now()

	// an export of the audit log (GET /audit/export, from v1.2.0 on), which records itself (audit.export) after the lines it
	// has: up to now, of the real clock the harness's audit log runs on
	until := time.Now().UTC().Format(time.RFC3339Nano)
	m.AuditExport = rdAuditExport{Path: "/audit/export?until=" + url.QueryEscape(until), File: "audit-export.jsonl"}
	ex := g.do("GET", m.AuditExport.Path, nil, nil, nil)
	if ex.Status != 200 || len(ex.Body) == 0 {
		t.Fatalf("GET %s: %d %s", m.AuditExport.Path, ex.Status, ex.Body)
	}
	rdWrite(t, exp, m.AuditExport.File, ex.Body)

	// nothing waits, nothing is left active: the data is what a gateway that was stopped cleanly leaves
	if st := g.do("GET", "/state", nil, nil, nil).json(t); st["pending_confirm"] != nil {
		t.Fatalf("a revision waits for its confirmation: %v", st)
	}
	if ov := g.do("GET", "/overlays", nil, nil, nil).json(t)["items"].([]any); len(ov) != 0 {
		t.Fatalf("overlays are active: %v", ov)
	}
	g.close()

	cfgPtr, err := os.ReadFile(filepath.Join(data, "revisions", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ptr struct {
		NextID int64 `json:"next_id"`
	}
	if err := json.Unmarshal(cfgPtr, &ptr); err != nil {
		t.Fatal(err)
	}
	m.Revisions.NextID = ptr.NextID
	gen, err := os.ReadFile(filepath.Join(data, "api", "generation"))
	if err != nil {
		t.Fatal(err)
	}
	m.Generation = strings.TrimSpace(string(gen))
	auditLog, err := os.ReadFile(filepath.Join(data, "audit", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(auditLog)), "\n")
	var last struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last.ID == "" {
		t.Fatalf("the last line of the audit log: %v %s", err, lines[len(lines)-1])
	}
	m.AuditLastID = last.ID
	// what v1.2.0 added to the audit log is in the data
	for _, action := range []string{"overlay.renew", "run.renew", "audit.export"} {
		if !strings.Contains(string(auditLog), `"action":"`+action+`"`) {
			t.Fatalf("the audit log of the release data has no %s", action)
		}
	}
	rdWriteJSONAt(t, filepath.Join(out, "partial-manifest.json"), m)
}

// rdCompiled writes what the engine compiled for the active revision id, with the overlays in force, to expected/<prefix>:
// the kernel as the apply left it (linux.json), the projection of the target (target.json), the TLS responder's
// configuration (tls-config.json) and the NTP server's (ntp-config.json, rdProjectNTP). It returns the preview.
func rdCompiled(t *testing.T, g *gw, serviceFile string, id int64, exp, prefix string) *engine.Preview {
	t.Helper()
	ctx := context.Background()
	rdWaitRetired(t, g)
	if _, err := g.e.Barrier(ctx); err != nil {
		t.Fatal(err)
	}
	linux := g.do("GET", "/state/linux", nil, nil, nil)
	if linux.Status != 200 {
		t.Fatalf("GET /state/linux: %d %s", linux.Status, linux.Body)
	}
	lj := linux.json(t)
	for _, k := range []string{"revision", "generation", "read_at"} {
		delete(lj, k)
	}
	rdWriteJSON(t, exp, prefix+"linux.json", lj)
	pv, err := g.e.Preview(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	targetJSON, err := json.Marshal(pv.Target)
	if err != nil {
		t.Fatal(err)
	}
	var keaDoc map[string]any
	if pv.Target.Kea != nil {
		if keaDoc, err = pv.Target.Kea.Config.Document(); err != nil {
			t.Fatal(err)
		}
	}
	dns := rdServiceGet(t, g, serviceFile, "/internal/dns/config")
	delete(dns, "generation")
	tlsCfg := rdServiceGet(t, g, serviceFile, "/internal/tls/config")
	delete(tlsCfg, "generation")
	rdWriteJSON(t, exp, prefix+"tls-config.json", tlsCfg)
	rdWriteJSON(t, exp, prefix+"ntp-config.json", rdProjectNTP(rdServiceGet(t, g, serviceFile, "/internal/ntp/config")))
	proj, err := rdProjectTarget(targetJSON, keaDoc, dns)
	if err != nil {
		t.Fatal(err)
	}
	rdWriteJSON(t, exp, prefix+"target.json", proj)
	return pv
}

// rdWaitRetired waits until the engine has deleted every tc class it keeps standing after a fault id lost its last
// traffic (make-before-break, apply.Retirer: the largest configured delay plus a second of the real clock, which the
// engine of the harness runs on). Such a class is what an earlier apply left for the packets queued in it, not what the
// configuration compiles to: when the leases give Camera_Hall its address, its fault cam-stream-lossy wins until the
// overlay of the profile clock-in-2038 on the same device overrides it a moment later, and without the wait the kernel
// was read with or without its classes by the speed of the machine.
func rdWaitRetired(t *testing.T, g *gw) {
	t.Helper()
	eventuallyTrue(t, "the retired tc classes are deleted", func() bool { return len(g.e.RetiringTC()) == 0 })
}

// rdPatch creates a candidate from a JSON Merge Patch against the active revision, with a message.
func rdPatch(t *testing.T, g *gw, message string, doc map[string]any) int64 {
	t.Helper()
	r := g.do("POST", "/revisions?message="+url.QueryEscape(message), doc,
		map[string]string{"Content-Type": "application/merge-patch+json", "If-Match": `"` + itoa(g.activeID()) + `"`}, nil)
	if r.Status != 201 {
		t.Fatalf("patch %q: %d %s", message, r.Status, r.Body)
	}
	return int64(r.json(t)["id"].(float64))
}

// rdApplyActive applies a revision that needs no confirmation and waits until the engine applied it.
// rdTimeFieldsNotStored returns the fields of model.TimeFault (by their JSON names) that no time part of a profile and
// no time step of a scenario in the configuration doc has.
func rdTimeFieldsNotStored(doc map[string]any) []string {
	seen := map[string]bool{}
	note := func(part any) {
		if m, ok := part.(map[string]any); ok {
			for k := range m {
				seen[k] = true
			}
		}
	}
	profiles, _ := doc["profiles"].(map[string]any)
	for _, p := range profiles {
		parts, _ := p.(map[string]any)["parts"].(map[string]any)
		note(parts["time"])
	}
	scenarios, _ := doc["scenarios"].(map[string]any)
	for _, sc := range scenarios {
		steps, _ := sc.(map[string]any)["steps"].([]any)
		for _, st := range steps {
			note(st.(map[string]any)["time"])
		}
	}
	var missing []string
	tf := reflect.TypeOf(model.TimeFault{})
	for i := 0; i < tf.NumField(); i++ {
		name, _, _ := strings.Cut(tf.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" && !seen[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return missing
}

func rdApplyActive(t *testing.T, g *gw, id int64) {
	t.Helper()
	if a := g.apply(id); a.Status != 200 || a.json(t)["status"] != "active" {
		t.Fatalf("applying revision %d: %d %s", id, a.Status, a.Body)
	}
	rdLastApplyOK(t, g, id)
}

// rdLastApplyOK waits for the engine and fails unless the last apply of the active revision id succeeded.
func rdLastApplyOK(t *testing.T, g *gw, id int64) {
	t.Helper()
	rdLastApply(t, g, id, "ok")
}

// rdLastApply waits for the engine and fails unless the last apply was of the active revision id, with that result.
func rdLastApply(t *testing.T, g *gw, id int64, result string) {
	t.Helper()
	if _, err := g.e.Barrier(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := g.do("GET", "/state", nil, nil, nil).json(t)
	la, _ := st["last_apply"].(map[string]any)
	if st["active_revision"] != float64(id) || la == nil || la["result"] != result || la["revision"] != float64(id) {
		b, _ := json.MarshalIndent(st, "", "  ")
		t.Fatalf("revision %d is not applied:\n%s", id, b)
	}
}

func rdString(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func rdCode(r resp) string {
	var m map[string]any
	if json.Unmarshal(r.Body, &m) == nil {
		return rdString(m, "code")
	}
	return ""
}

func rdWrite(t *testing.T, dir, rel string, b []byte) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func rdWriteJSON(t *testing.T, dir, rel string, v any) {
	t.Helper()
	rdWriteJSONAt(t, filepath.Join(dir, filepath.FromSlash(rel)), v)
}

func rdWriteJSONAt(t *testing.T, p string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// rdSave GETs a JSON object and writes the body as the release served it.
func rdSave(t *testing.T, g *gw, dir, rel, path string) map[string]any {
	t.Helper()
	b := rdSaveRaw(t, g, dir, rel, path)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return m
}

func rdSaveRaw(t *testing.T, g *gw, dir, rel, path string) []byte {
	t.Helper()
	r := g.do("GET", path, nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("GET %s: %d %s", path, r.Status, r.Body)
	}
	rdWrite(t, dir, rel, r.Body)
	return r.Body
}

// rdServiceGet GETs what a service container reads, with the service token.
func rdServiceGet(t *testing.T, g *gw, tokenFile, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	admin := g.token
	g.token = strings.TrimSpace(string(raw))
	defer func() { g.token = admin }()
	r := g.do("GET", path, nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("GET %s: %d %s", path, r.Status, r.Body)
	}
	return r.json(t)
}

// rdServicePost POSTs what a service container sends, with the service token.
func rdServicePost(t *testing.T, g *gw, tokenFile, path string, body any) {
	t.Helper()
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	admin := g.token
	g.token = strings.TrimSpace(string(raw))
	defer func() { g.token = admin }()
	if r := g.do("POST", path, body, nil, nil); r.Status != 204 {
		t.Fatalf("POST %s: %d %s", path, r.Status, r.Body)
	}
}

// rdTimeRun runs the stored scenario stale-clock to its end and writes what the release serves of the run. The generator
// is the NTP server meanwhile: esp32-42 asks the gateway's address for the time every quarter of a second of the API's
// clock (which moves on in steps of 25 ms), and each query is posted to the query log as the server posts it, with the time fault that answered it (the
// overlay of the entry of GET /internal/ntp/config for the device's address and port 123), so that the waits end, the
// check sees the queries and no fault of the run is a zero hit.
func rdTimeRun(t *testing.T, g *gw, clk *clock.Fake, serviceFile, exp string) rdRun {
	t.Helper()
	r := g.postRun(map[string]any{"scenario": "stale-clock"}, "")
	if r.Status != 201 && r.Status != 202 {
		t.Fatalf("POST /runs (stale-clock): %d %s", r.Status, r.Body)
	}
	id := rdString(r.json(t), "id")
	tick := 0
	eventuallyTrue(t, "the run of stale-clock ends", func() bool {
		if st := rdString(g.run(id), "status"); st != "queued" && st != "running" {
			return true
		}
		if tick%10 == 0 {
			entry := map[string]any{"time": clk.Now().UTC().Format(time.RFC3339Nano), "client": rdEspAddr, "port": 123, "version": 4,
				"kind": "query", "answer": "normal", "server": "10.10.0.1:123"}
			if f := rdNTPFaultOf(t, rdServiceGet(t, g, serviceFile, "/internal/ntp/config"), rdEspAddr, 123); f != "" {
				entry["fault"] = f
			}
			rdServicePost(t, g, serviceFile, "/internal/ntp/queries", []any{entry})
		}
		tick++
		// the API's clock moves on in small steps, once the engine has applied what is due, so that no step is handed over
		// late (more than 100 ms of that clock after its time: step_late)
		if _, err := g.e.Barrier(context.Background()); err != nil {
			t.Fatal(err)
		}
		// (v1.2.0 reads the counters of the overlays a remove or the restore takes away before it hands the step over, in
		// real time, while this loop moves the clock on: steps of 25 ms with as long a pause keep that read under the
		// threshold of step_late, as the steps of 50 ms with a pause of 10 ms of v1.1.0's generator do not)
		time.Sleep(25 * time.Millisecond)
		clk.Advance(25 * time.Millisecond)
		return false
	})
	final := g.run(id)
	if final["status"] != "passed" || len(final["checks"].([]any)) != 1 {
		b, _ := json.MarshalIndent(map[string]any{"status": final["status"], "reason": final["reason"], "steps": final["steps"], "checks": final["checks"], "warnings": final["warnings"]}, "", "  ")
		t.Fatalf("the run of stale-clock:\n%s", b)
	}
	if w, _ := final["warnings"].([]any); len(w) != 0 {
		t.Fatalf("the run of stale-clock has warnings (every time fault of it answered a query): %v", w)
	}
	for _, f := range []string{"report.json", "report.xml", "events"} {
		rdSaveRaw(t, g, exp, "runs/"+id+"/"+f, "/runs/"+id+"/"+f)
	}
	return rdRun{ID: id, Scenario: "stale-clock", Status: rdString(final, "status")}
}

// rdNTPFaultOf is the overlay of the time fault the NTP server answers a client's query on a port with, "" for the
// correct time: the first entry of the server's configuration whose sources contain the client and whose port is the port.
func rdNTPFaultOf(t *testing.T, cfg map[string]any, client string, port int) string {
	t.Helper()
	addr, err := netip.ParseAddr(client)
	if err != nil {
		t.Fatal(err)
	}
	faults, _ := cfg["faults"].([]any)
	for _, it := range faults {
		f, _ := it.(map[string]any)
		if p, _ := f["port"].(float64); int(p) != port {
			continue
		}
		srcs, _ := f["sources"].([]any)
		for _, s := range srcs {
			src, _ := s.(string)
			pfx, err := netip.ParsePrefix(src)
			if err != nil {
				a, aerr := netip.ParseAddr(src)
				if aerr != nil {
					t.Fatalf("a source of the NTP server's configuration: %q", src)
				}
				pfx = netip.PrefixFrom(a, a.BitLen())
			}
			if pfx.Contains(addr) {
				return rdString(f, "overlay")
			}
		}
	}
	return ""
}

func rdPEMSHA256(t *testing.T, b []byte) string {
	t.Helper()
	blk, _ := pem.Decode(b)
	if blk == nil {
		t.Fatalf("not PEM: %s", b)
	}
	s := sha256.Sum256(blk.Bytes)
	return hex.EncodeToString(s[:])
}

// ---- the old side of the downgrade check (tools/releasedata/check-downgrade.sh) ----------------------------------------
//
// These run in the worktree of v1.2.0 too, on what TestTheDataOfTheLastReleaseGoesBackToItAfterAnUpgrade of the newer
// build left: the release data after an upgrade by the newer build (migrated, $CHAOSGW_RELEASEDATA_MIGRATED) and the same
// after `chaosgw schema-restore` ($CHAOSGW_RELEASEDATA_REOPEN), with what was made after the upgrade
// ($CHAOSGW_RELEASEDATA_AFTER) and the manifest of the release data ($CHAOSGW_RELEASEDATA_MANIFEST).

// rdAfterUpgrade is after-upgrade.json.
type rdAfterUpgrade struct {
	Release       string                      `json:"release"`
	MovedRevision int64                       `json:"moved_revision"`
	NextID        int64                       `json:"next_id"`
	Active        int64                       `json:"active"`
	Token         rdToken                     `json:"token"`
	Run           struct{ ID, Status string } `json:"run"`
	AuditIDs      map[string]string           `json:"audit_ids"`
	APIClockEnd   time.Time                   `json:"api_clock_end"`
}

// The release refuses the store the newer build migrated with the schema version it needs, and does not take it for a
// damaged one (which would end in safe mode with the last known good revision).
func TestTheMigratedStoreIsRefusedByThisRelease(t *testing.T) {
	migrated := os.Getenv("CHAOSGW_RELEASEDATA_MIGRATED")
	if migrated == "" {
		t.Skip("CHAOSGW_RELEASEDATA_MIGRATED is not set: tools/releasedata/check-downgrade.sh runs this test")
	}
	st, err := store.Open(filepath.Join(migrated, "revisions"))
	if err == nil {
		_ = st.Close()
		t.Fatal("v1.2.0 opened the store of the newer build")
	}
	var newer *store.ErrNewerSchema
	var corrupt *store.ErrCorrupt
	if !errors.As(err, &newer) || newer.Found <= store.SchemaVersion || errors.As(err, &corrupt) {
		t.Fatalf("v1.2.0's store.Open: %v (want *store.ErrNewerSchema, not *store.ErrCorrupt)", err)
	}
	if err := store.CheckSchema(filepath.Join(migrated, "revisions")); !errors.As(err, &newer) {
		t.Errorf("v1.2.0's schema check: %v", err)
	}
	t.Logf("v1.2.0 refuses the migrated store: %v", err)
}

// The release reopens the restored store with what it had at the upgrade: the active revision applied, its revision history
// (the revision made after the upgrade is not in it, and its id is not handed out again), its tokens and the one made after
// the upgrade, its password, its CA; and it serves the run and the audit lines the newer build wrote.
func TestReopenTheReleaseDataAfterADowngrade(t *testing.T) {
	restored := os.Getenv("CHAOSGW_RELEASEDATA_REOPEN")
	if restored == "" {
		t.Skip("CHAOSGW_RELEASEDATA_REOPEN is not set: tools/releasedata/check-downgrade.sh runs this test")
	}
	var m rdManifest
	rdReadJSON(t, os.Getenv("CHAOSGW_RELEASEDATA_MANIFEST"), &m)
	var after rdAfterUpgrade
	rdReadJSON(t, os.Getenv("CHAOSGW_RELEASEDATA_AFTER"), &after)

	// a copy: the gateway writes. With the service namespace the data was written with, which the harness of v1.2.0 gives
	// the simulated kernel before the engine applies at its start (options.kernel)
	root := t.TempDir()
	rdCopyTree(t, restored, root)
	clk := clock.NewFake(after.APIClockEnd.Add(time.Minute))
	g := newGW(t, func(o *options) {
		o.root, o.apiClock, o.serviceNS = root, clk, m.Host.ServiceNS
		o.kernel = func(k *kernelsim.Kernel) { k.ServiceNamespace(m.Host.ServiceNS) }
	})
	if _, err := g.e.Barrier(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.token = after.Token.Value
	for _, tk := range m.Tokens {
		if tk.Name == "rd-full" {
			g.token = tk.Value
		}
	}

	st := g.do("GET", "/state", nil, nil, nil).json(t)
	if st["safe_mode"] != false || st["active_revision"] != float64(m.Revisions.Active) {
		b, _ := json.MarshalIndent(st, "", "  ")
		t.Fatalf("v1.2.0 after the downgrade:\n%s", b)
	}
	rdLastApplyOK(t, g, m.Revisions.Active)

	var ids []float64
	for _, it := range g.do("GET", "/revisions", nil, nil, nil).json(t)["items"].([]any) {
		ids = append(ids, it.(map[string]any)["id"].(float64))
	}
	var want []float64
	for _, h := range m.Revisions.History {
		want = append(want, float64(h.ID)) // newest first, as GET /revisions lists them
	}
	if !rdSameIDs(ids, want) {
		t.Errorf("the revisions after the downgrade: %v, the release had %v (the one made after the upgrade, %d, is not among them)", ids, want, after.MovedRevision)
	}
	id := rdPatch(t, g, "after the downgrade", map[string]any{"uplink": map[string]any{"gateway": "203.0.113.12"}})
	if id < after.NextID || id <= after.MovedRevision {
		t.Errorf("the next revision got the id %d; %d was handed out after the upgrade", id, after.MovedRevision)
	}

	for _, tk := range append(append([]rdToken(nil), m.Tokens...), after.Token) {
		g.token = tk.Value
		r := g.do("GET", "/auth/session", nil, nil, nil)
		if tk.Revoked {
			if r.Status != 401 {
				t.Errorf("the revoked token %s: %d", tk.Name, r.Status)
			}
			continue
		}
		if r.Status != 200 || r.json(t)["scope"] != tk.Scope {
			t.Errorf("the token %s (%s): %d %s", tk.Name, tk.Scope, r.Status, r.Body)
		}
	}
	g.token = after.Token.Value
	if r := g.do("POST", "/auth/login", map[string]any{"password": m.AdminPassword}, map[string]string{"Authorization": ""}, nil); r.Status != 200 {
		t.Errorf("the password of the release: %d %s", r.Status, r.Body)
	}
	if got := rdPEMSHA256(t, g.do("GET", "/tls/ca", nil, nil, nil).Body); got != m.TestCASHA256 {
		t.Errorf("the test CA after the downgrade: %s, the release had %s", got, m.TestCASHA256)
	}

	// the run the newer build made, perhaps with a step or a check v1.2.0 does not know: the API serves it as it is stored (a
	// real v1.2.0 has no response validation; the harness's check of the response against v1.2.0's spec is off for these
	// calls)
	g.noContract = true
	r := g.do("GET", "/runs/"+after.Run.ID, nil, nil, nil)
	g.noContract = false
	if r.Status != 200 || r.json(t)["status"] != after.Run.Status {
		t.Errorf("GET /runs/%s after the downgrade: %d %s", after.Run.ID, r.Status, r.Body)
	}
	g.noContract = true
	list := g.do("GET", "/runs", nil, nil, nil)
	g.noContract = false
	if list.Status != 200 || !strings.Contains(string(list.Body), after.Run.ID) {
		t.Errorf("GET /runs after the downgrade does not list %s: %d %s", after.Run.ID, list.Status, list.Body)
	}
	for _, run := range m.Runs {
		if r := g.do("GET", "/runs/"+run.ID, nil, nil, nil); r.Status != 200 || r.json(t)["status"] != run.Status {
			t.Errorf("the run %s of the release: %d %s", run.ID, r.Status, r.Body)
		}
	}

	// the audit lines the newer build wrote
	served := map[string]string{}
	for _, it := range g.do("GET", "/audit?limit=100", nil, nil, nil).json(t)["items"].([]any) {
		e := it.(map[string]any)
		served[e["id"].(string)] = rdString(e, "action")
	}
	for id, action := range after.AuditIDs {
		if served[id] != action {
			t.Errorf("the audit line %s (%s) written after the upgrade is served as %q", id, action, served[id])
		}
	}
}

func rdReadJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func rdSameIDs(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func rdCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

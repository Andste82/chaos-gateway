package ctl

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const explainAnswer = `{
  "generation": 7,
  "source": {"ip": "10.10.0.31", "device": {"id": "00000000-0000-4000-8000-0000000000d1", "name": "esp32-42"}, "network": {"id": "00000000-0000-4000-8000-0000000000a1", "name": "IoT"}},
  "destination": {"hostname": "mqtt.example.com", "resolved": ["203.0.113.10"]},
  "access": {"verdict": "drop", "layer": "overlay_rule", "rule": "00000000-0000-4000-8000-0000000000e1", "reason": "overlay rule 1 drops tcp 8883"},
  "faults": [{"family": "impairment",
    "winner": {"family": "impairment", "id": "00000000-0000-4000-8000-0000000000f1", "layer": "overlay", "name": "bad-lte", "summary": "upload 200 ms, download 200 ms"},
    "overridden": [{"family": "impairment", "id": "00000000-0000-4000-8000-0000000000f2", "layer": "config", "name": "slow", "reason": "overlay layer wins (D24)"}]}],
  "route": {"gateway": "192.0.2.1", "interface": "eth0"}
}`

func explainGateway(t *testing.T) (run func(args ...string) (int, string, string), query func() url.Values) {
	t.Helper()
	var mu sync.Mutex
	var last url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/explain" || r.Header.Get("Authorization") != "Bearer t" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		last = r.URL.Query()
		mu.Unlock()
		if r.URL.Query().Get("device") == "ghost" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"title": "not found", "status": 404, "code": "not_found", "detail": "no device ghost"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(explainAnswer))
	}))
	t.Cleanup(srv.Close)
	run = func(args ...string) (int, string, string) {
		mu.Lock()
		last = nil
		mu.Unlock()
		var out, errb bytes.Buffer
		code := Run(args, Env{Stdout: &out, Stderr: &errb, Getenv: func(k string) string {
			return map[string]string{"CHAOSGW_URL": srv.URL, "CHAOSGW_TOKEN": "t"}[k]
		}})
		return code, out.String(), errb.String()
	}
	query = func() url.Values { mu.Lock(); defer mu.Unlock(); return last }
	return run, query
}

// explain is a thin GET /explain: the flags are the query, the answer is shown in words or as the API's JSON.
func TestExplainAsksTheGatewayAboutOneTrafficTuple(t *testing.T) {
	run, query := explainGateway(t)

	code, out, errb := run("explain", "--device", "esp32-42", "--dst", "mqtt.example.com", "--protocol", "tcp", "--port", "8883")
	if code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	if q := query(); q.Get("device") != "esp32-42" || q.Get("dst") != "mqtt.example.com" || q.Get("protocol") != "tcp" || q.Get("port") != "8883" || q.Get("src") != "" {
		t.Errorf("the query: %v", q)
	}
	for _, want := range []string{
		"esp32-42 (10.10.0.31, network IoT) -> mqtt.example.com (203.0.113.10) tcp/8883",
		"access: DROP (overlay_rule): overlay rule 1 drops tcp 8883 [rule 00000000-0000-4000-8000-0000000000e1]",
		"impairment: bad-lte [overlay] upload 200 ms, download 200 ms",
		"overridden: slow [config] (overlay layer wins (D24))",
		"(the faults take effect only when the access verdict is allow)",
		"route: via 192.0.2.1 dev eth0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// the source can be an address; protocol and port are optional and are not sent when not given
	if code, _, errb = run("explain", "--src", "10.10.0.31", "--dst", "203.0.113.10"); code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	if q := query(); q.Get("src") != "10.10.0.31" || q.Get("device") != "" || q.Has("protocol") || q.Has("port") {
		t.Errorf("the query: %v", q)
	}

	// --json is the API's answer
	code, out, _ = run("explain", "--device", "esp32-42", "--dst", "203.0.113.10", "--json")
	var ex map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &ex) != nil || ex["generation"] != float64(7) || ex["access"].(map[string]any)["verdict"] != "drop" {
		t.Errorf("%d %s", code, out)
	}

	// what the gateway refuses is 2 with its explanation
	if code, _, errb = run("explain", "--device", "ghost", "--dst", "203.0.113.10"); code != ExitError || !strings.Contains(errb, "no device ghost") {
		t.Errorf("%d %s", code, errb)
	}

	// usage errors are 2 and ask nothing
	for name, args := range map[string][]string{
		"no source":        {"explain", "--dst", "203.0.113.10"},
		"two sources":      {"explain", "--device", "d", "--src", "10.0.0.1", "--dst", "203.0.113.10"},
		"no destination":   {"explain", "--device", "d"},
		"a bad protocol":   {"explain", "--device", "d", "--dst", "203.0.113.10", "--protocol", "sctp"},
		"a bad port":       {"explain", "--device", "d", "--dst", "203.0.113.10", "--port", "70000"},
		"a port of zero":   {"explain", "--device", "d", "--dst", "203.0.113.10", "--port", "0"},
		"an argument left": {"explain", "--device", "d", "--dst", "203.0.113.10", "extra"},
	} {
		if code, _, errb := run(args...); code != ExitError || query() != nil {
			t.Errorf("%s: %d %q %v", name, code, errb, query())
		}
	}
}

// explainAnswering is a gateway whose GET /explain answers with this document.
func explainAnswering(t *testing.T, answer string) func(args ...string) (int, string, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/explain" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := Run(args, Env{Stdout: &out, Stderr: &errb, Getenv: func(k string) string {
			return map[string]string{"CHAOSGW_URL": srv.URL, "CHAOSGW_TOKEN": "t"}[k]
		}})
		return code, out.String(), errb.String()
	}
}

// explainOf is an explanation with this source device and destination (#166).
func explainOf(sourceDNS, destination, reason string) string {
	return `{"generation": 7,
  "source": {"ip": "10.10.0.31", "device": {"id": "00000000-0000-4000-8000-0000000000d1", "name": "esp32-42"` + sourceDNS + `}, "network": {"id": "00000000-0000-4000-8000-0000000000a1", "name": "IoT"}},
  "destination": ` + destination + `,
  "access": {"verdict": "allow", "layer": "access_matrix", "reason": "` + reason + `"},
  "faults": []}`
}

// The source line names the device's DNS name while the gateway's DNS answers it; a name that does not resolve is left out.
func TestExplainShowsTheDNSNameOfTheSource(t *testing.T) {
	run := explainAnswering(t, explainOf(`, "dns": {"name": "esp32-42", "derived": true, "fqdn": "esp32-42.iot.test", "address": "10.10.0.31", "status": "resolves"}`,
		`{"ip": "203.0.113.10"}`, "the access matrix allows it"))
	code, out, errb := run("explain", "--device", "esp32-42", "--dst", "203.0.113.10")
	if code != 0 || !strings.Contains(out, "esp32-42 (10.10.0.31, network IoT, esp32-42.iot.test) -> 203.0.113.10\n") {
		t.Errorf("%d %s %s", code, out, errb)
	}
	for _, status := range []string{"taken", "no_address", "outside_network", "shadowed"} {
		run = explainAnswering(t, explainOf(`, "dns": {"name": "esp32-42", "derived": true, "fqdn": "esp32-42.iot.test", "status": "`+status+`"}`,
			`{"ip": "203.0.113.10"}`, "the access matrix allows it"))
		if code, out, _ := run("explain", "--device", "esp32-42", "--dst", "203.0.113.10"); code != 0 || !strings.Contains(out, "esp32-42 (10.10.0.31, network IoT) -> 203.0.113.10\n") {
			t.Errorf("%s: %d %s", status, code, out)
		}
	}
}

// A destination name in a zone of the gateway is resolved by the gateway itself: the line shows the address and the device
// that owns it, or that the zone has no such name. An address of a device names the device and its DNS name.
func TestExplainShowsTheResolvedDeviceNameOfTheDestination(t *testing.T) {
	cam := `"device": {"id": "00000000-0000-4000-8000-0000000000c1", "name": "Kamera_Flur_1", "dns": {"name": "kamera-flur-1", "derived": true, "fqdn": "kamera-flur-1.lab.internal", "address": "10.10.0.11", "status": "resolves"}}`
	for _, tc := range []struct {
		dst, destination, reason, want string
	}{
		{"kamera-flur-1.lab.internal", `{"hostname": "kamera-flur-1.lab.internal", "resolved": ["10.10.0.11"], ` + cam + `}`, "the access matrix allows it",
			"esp32-42 (10.10.0.31, network IoT) -> kamera-flur-1.lab.internal (10.10.0.11, device Kamera_Flur_1)\n"},
		// asked in another case and with the trailing dot, the FQDN is not repeated
		{"Kamera-Flur-1.LAB.internal.", `{"hostname": "kamera-flur-1.lab.internal", "resolved": ["10.10.0.11"], ` + cam + `}`, "the access matrix allows it",
			"-> Kamera-Flur-1.LAB.internal. (10.10.0.11, device Kamera_Flur_1)\n"},
		{"10.10.0.11", `{"ip": "10.10.0.11", ` + cam + `}`, "the access matrix allows it",
			"-> 10.10.0.11 (device Kamera_Flur_1, kamera-flur-1.lab.internal)\n"},
		{"unknown.lab.internal", `{"hostname": "unknown.lab.internal", "resolved": []}`, "unknown.lab.internal is not in the zone lab.internal (NXDOMAIN): the traffic cannot be placed without an address",
			"-> unknown.lab.internal (NXDOMAIN in lab.internal)\n"},
		{"lab.internal", `{"hostname": "lab.internal", "resolved": []}`, "lab.internal has no A record in the zone lab.internal (NODATA): the traffic cannot be placed without an address",
			"-> lab.internal (NODATA, no A record in lab.internal)\n"},
		// a reason that does not name the zone still says that the gateway answered
		{"unknown.lab.internal", `{"hostname": "unknown.lab.internal", "resolved": []}`, "",
			"-> unknown.lab.internal (NXDOMAIN in the gateway's DNS)\n"},
		// a name outside every zone is unchanged
		{"mqtt.example.com", `{"hostname": "mqtt.example.com"}`, "the access matrix allows it", "-> mqtt.example.com\n"},
	} {
		run := explainAnswering(t, explainOf("", tc.destination, tc.reason))
		code, out, errb := run("explain", "--device", "esp32-42", "--dst", tc.dst)
		if code != 0 || !strings.Contains(out, tc.want) {
			t.Errorf("%s: %d want %q in\n%s%s", tc.dst, code, tc.want, out, errb)
		}
	}
	// the NXDOMAIN reason is on the access line as the gateway wrote it
	run := explainAnswering(t, explainOf("", `{"hostname": "unknown.lab.internal", "resolved": []}`, "unknown.lab.internal is not in the zone lab.internal (NXDOMAIN)"))
	if _, out, _ := run("explain", "--device", "esp32-42", "--dst", "unknown.lab.internal"); !strings.Contains(out, "access: ALLOW (access_matrix): unknown.lab.internal is not in the zone lab.internal (NXDOMAIN)") {
		t.Errorf("%s", out)
	}
}

package ctl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const (
	camID    = "00000000-0000-4000-8000-0000000000c1"
	otherID  = "00000000-0000-4000-8000-0000000000c2"
	foundID  = "00000000-0000-4000-8000-0000000000d1"
	clientID = "00000000-0000-4000-8000-0000000000e1"
	probeID  = "00000000-0000-4000-8000-0000000000f1"
	iotNetID = "00000000-0000-4000-8000-0000000000a1"
	labNetID = "00000000-0000-4000-8000-0000000000a2"
)

// deviceGateway answers like the device, network and revision parts of the API: GET /devices/{ref} finds a device by
// its UUID or its name (ignoring case) as the gateway does, and a revision that is applied changes the dns_name of the
// device it patches, so the device read after the apply shows the new name.
type deviceGateway struct {
	t  *testing.T
	mu sync.Mutex
	// log holds the requests, as "METHOD path"
	log []string
	// devices by id, as the API's JSON
	devices map[string]map[string]any
	// patches are the bodies of POST /revisions, headers their If-Match and Content-Type
	patches []map[string]any
	headers []http.Header
	// refuseCreate and refuseApply answer POST /revisions or its apply with 422
	refuseCreate, refuseApply bool
}

func newDeviceGateway(t *testing.T) *deviceGateway {
	dns := func(label string, derived bool, status string, extra map[string]any) map[string]any {
		d := map[string]any{"name": label, "derived": derived, "network": iotNetID, "fqdn": label + ".lab.internal", "status": status}
		for k, v := range extra {
			d[k] = v
		}
		return d
	}
	return &deviceGateway{t: t, devices: map[string]map[string]any{
		camID: {"id": camID, "name": "Kamera_Flur_1", "origin": "configured", "network": iotNetID,
			"config":   map[string]any{"name": "Kamera_Flur_1", "network": iotNetID},
			"observed": map[string]any{"online": true, "addresses": []any{"10.10.0.11"}},
			"dns":      dns("kamera-flur-1", true, "resolves", map[string]any{"address": "10.10.0.11"})},
		// placed by observation in the lab network, where the camera's label is the other device's
		otherID: {"id": otherID, "name": "Kamera.Flur.1", "origin": "configured",
			"config":   map[string]any{"name": "Kamera.Flur.1"},
			"observed": map[string]any{"online": false, "addresses": []any{"10.20.0.7"}},
			"dns": map[string]any{"name": "kamera-flur-1", "derived": true, "network": labNetID, "fqdn": "kamera-flur-1.lab.internal",
				"status": "taken", "taken_by": camID}},
		foundID: {"id": foundID, "name": "dev-020000000031", "origin": "discovered", "network": iotNetID,
			"observed": map[string]any{"online": true, "addresses": []any{"10.10.0.31"}}},
		clientID: {"id": clientID, "name": "phone", "origin": "wireguard_client",
			"observed": map[string]any{"online": false},
			"dns":      map[string]any{"name": "phone", "derived": true, "status": "no_domain"}},
		probeID: {"id": probeID, "name": "ci-probe", "origin": "probe", "network": iotNetID, "observed": map[string]any{"online": false}},
	}}
}

func (f *deviceGateway) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api/v1")
		f.log = append(f.log, r.Method+" "+path)
		w.Header().Set("Content-Type", "application/json")
		problem := func(status int, code, detail string, errs ...map[string]any) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			p := map[string]any{"title": code, "status": status, "code": code, "detail": detail}
			if len(errs) > 0 {
				p["errors"] = errs
			}
			_ = json.NewEncoder(w).Encode(p)
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/devices/"):
			ref := strings.TrimPrefix(path, "/devices/")
			dv := f.devices[ref]
			for _, d := range f.devices {
				if dv == nil && strings.EqualFold(d["name"].(string), ref) {
					dv = d
				}
			}
			if dv == nil {
				problem(404, "not_found", "no device "+ref)
				return
			}
			_ = json.NewEncoder(w).Encode(dv)
		case r.Method == http.MethodGet && path == "/networks":
			_, _ = fmt.Fprintf(w, `{"items":[{"id":%q,"config":{"name":"IoT"}},{"id":%q,"config":{"name":"Lab"}}]}`, iotNetID, labNetID)
		case r.Method == http.MethodGet && path == "/revisions/active":
			w.Header().Set("ETag", `"41"`)
			_, _ = w.Write([]byte(`{"id":41}`))
		case r.Method == http.MethodPost && path == "/revisions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.patches = append(f.patches, body)
			f.headers = append(f.headers, r.Header.Clone())
			if f.refuseCreate {
				problem(422, "validation_failed", "the configuration is invalid",
					map[string]any{"path": "/devices/" + camID + "/dns_name", "code": "duplicate_dns_name", "message": "cam.lab.internal is the name of esp32-42 too; set another dns_name"})
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":42,"state":"candidate","created_at":"2026-11-30T12:00:00Z","message":"x"}`))
		case r.Method == http.MethodPost && path == "/revisions/42/apply":
			if f.refuseApply {
				problem(422, "validation_failed", "the compiler refuses the revision")
				return
			}
			for id, ch := range f.patches[len(f.patches)-1]["devices"].(map[string]any) {
				d := f.devices[id]["dns"].(map[string]any)
				if label, ok := ch.(map[string]any)["dns_name"].(string); ok {
					d["name"], d["derived"], d["fqdn"] = label, false, label+".lab.internal"
				} else {
					d["name"], d["derived"], d["fqdn"] = "kamera-flur-1", true, "kamera-flur-1.lab.internal"
				}
			}
			_, _ = w.Write([]byte(`{"status":"applied","revision":42,"generation":7}`))
		case r.Method == http.MethodDelete && path == "/revisions/42":
			w.WriteHeader(http.StatusNoContent)
		default:
			problem(404, "not_found", "no "+path)
		}
	})
}

func (f *deviceGateway) run(args ...string) (int, string, string) {
	f.t.Helper()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	var out, errb bytes.Buffer
	code := Run(args, Env{Stdout: &out, Stderr: &errb, Getenv: func(k string) string {
		return map[string]string{"CHAOSGW_URL": srv.URL, "CHAOSGW_TOKEN": "t"}[k]
	}})
	return code, out.String(), errb.String()
}

func (f *deviceGateway) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

// writes is the requests that change something.
func (f *deviceGateway) writes() []string {
	var w []string
	for _, c := range f.calls() {
		if !strings.HasPrefix(c, "GET ") {
			w = append(w, c)
		}
	}
	return w
}

// show asks the gateway for the device by the name or UUID it was given and prints its DNS name with the address the
// proxy answers, the network by name; --json is the API's view.
func TestDeviceShowPrintsTheDNSNameAndItsAddress(t *testing.T) {
	f := newDeviceGateway(t)
	for _, ref := range []string{"Kamera_Flur_1", "kamera_flur_1", camID} {
		code, out, errb := f.run("device", "show", ref)
		if code != 0 {
			t.Fatalf("%s: %d %s", ref, code, errb)
		}
		for _, want := range []string{
			"name:       Kamera_Flur_1\n",
			"id:         " + camID + "\n",
			"origin:     configured\n",
			"network:    IoT\n",
			"addresses:  10.10.0.11\n",
			"online:     yes\n",
			"dns label:  kamera-flur-1 (derived from the name)\n",
			"dns:        kamera-flur-1.lab.internal -> 10.10.0.11\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: the output lacks %q:\n%s", ref, want, out)
			}
		}
	}
	// the gateway resolves the reference: chaosctl asks for the device by what it was given, escaped
	calls := f.calls()
	if calls[0] != "GET /devices/Kamera_Flur_1" {
		t.Errorf("the first request: %v", calls)
	}

	code, out, _ := f.run("device", "show", camID, "--json")
	var dv map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &dv) != nil || dv["id"] != camID {
		t.Fatalf("%d %s", code, out)
	}
	if d := dv["dns"].(map[string]any); d["fqdn"] != "kamera-flur-1.lab.internal" || d["address"] != "10.10.0.11" || d["status"] != "resolves" {
		t.Errorf("--json is the API's view: %v", d)
	}

	// a name another device holds names that device; the network whose domain applies is the one it is seen in
	code, out, _ = f.run("device", "show", "Kamera.Flur.1")
	if code != 0 || !strings.Contains(out, "network:    -\n") || !strings.Contains(out, "dns label:  kamera-flur-1 (derived from the name), in the network Lab\n") ||
		!strings.Contains(out, "dns:        kamera-flur-1.lab.internal is taken by the device Kamera_Flur_1; set another --dns-name\n") {
		t.Errorf("%d %s", code, out)
	}
	// a discovered device and a probe have no DNS name, a client without a domain says why
	if code, out, _ = f.run("device", "show", foundID); code != 0 || !strings.Contains(out, "origin:     discovered\n") || !strings.Contains(out, "adopt it first") || strings.Contains(out, "dns label:") {
		t.Errorf("%d %s", code, out)
	}
	if code, out, _ = f.run("device", "show", "ci-probe"); code != 0 || !strings.Contains(out, "dns:        - (a probe has no DNS name)\n") {
		t.Errorf("%d %s", code, out)
	}
	if code, out, _ = f.run("device", "show", "phone"); code != 0 || !strings.Contains(out, "dns:        no name: the device has no network") {
		t.Errorf("%d %s", code, out)
	}
	// a device the gateway does not know is 2 with its explanation
	if code, _, errb := f.run("device", "show", "ghost"); code != ExitError || !strings.Contains(errb, "no device ghost") {
		t.Errorf("%d %s", code, errb)
	}
	if code, _, _ := f.run("device", "show"); code != ExitError {
		t.Errorf("show without a device: %d", code)
	}
}

// Every status of a device's DNS name is said in words.
func TestEveryStatusOfTheDNSNameIsSaidInWords(t *testing.T) {
	for status, want := range map[string]string{
		"resolves":        "cam.lab.internal -> 10.10.0.11",
		"no_domain":       "no name: the device's network has no DNS domain (dns.domain)",
		"no_label":        "no name: the device's name gives no DNS label; set one with --dns-name",
		"no_address":      "cam.lab.internal is NXDOMAIN: the device has no fixed IP and no address the gateway sees",
		"outside_network": "cam.lab.internal is NXDOMAIN: the device is seen only at addresses outside its network",
		"taken":           "cam.lab.internal is the gateway's own name; set another --dns-name",
		"shadowed":        "cam.lab.internal is answered by a static DNS entry of the same name, not with the device's address",
	} {
		f := newDeviceGateway(t)
		d := f.devices[camID]["dns"].(map[string]any)
		d["status"], d["fqdn"] = status, "cam.lab.internal"
		if code, out, errb := f.run("device", "show", camID); code != 0 || !strings.Contains(out, "dns:        "+want+"\n") {
			t.Errorf("%s: %d %s %s", status, code, out, errb)
		}
	}
}

// set reads the device from the gateway, patches it by its UUID against the active revision and applies the revision,
// then prints what the DNS answers now.
func TestDeviceSetDNSNameSendsAMergePatchAndApplies(t *testing.T) {
	f := newDeviceGateway(t)
	code, out, errb := f.run("device", "set", "kamera_flur_1", "--dns-name", "cam")
	if code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	if len(f.patches) != 1 {
		t.Fatalf("patches: %v", f.patches)
	}
	got, _ := json.Marshal(f.patches[0])
	if want := `{"devices":{"` + camID + `":{"dns_name":"cam"}}}`; string(got) != want {
		t.Errorf("the patch %s, want %s", got, want)
	}
	if h := f.headers[0]; h.Get("If-Match") != `"41"` || h.Get("Content-Type") != "application/merge-patch+json" {
		t.Errorf("the headers: %v", h)
	}
	if w := f.writes(); strings.Join(w, ",") != "POST /revisions,POST /revisions/42/apply" {
		t.Errorf("the writes: %v", w)
	}
	if !strings.Contains(out, "set the DNS name of Kamera_Flur_1 to cam in revision 42\n") || !strings.Contains(out, "dns:        cam.lab.internal -> 10.10.0.11\n") {
		t.Errorf("%s", out)
	}

	// --message names the revision, --json prints what was set
	f = newDeviceGateway(t)
	code, out, _ = f.run("device", "set", camID, "--dns-name", "cam", "--message", "rename the camera", "--json")
	var res map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || res["dns_name"] != "cam" || res["revision"] != float64(42) || res["id"] != camID {
		t.Errorf("%d %s", code, out)
	}
	if c := f.calls(); !strings.Contains(strings.Join(c, ","), "POST /revisions") {
		t.Errorf("%v", c)
	}
}

// --dns-name "" removes the label (null in the merge patch), so it is derived again; set without a change is a usage error
// and asks the gateway nothing.
func TestAnEmptyDNSNameRemovesIt(t *testing.T) {
	f := newDeviceGateway(t)
	code, out, errb := f.run("device", "set", "Kamera_Flur_1", "--dns-name", "")
	if code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	got, _ := json.Marshal(f.patches[0])
	if want := `{"devices":{"` + camID + `":{"dns_name":null}}}`; string(got) != want {
		t.Errorf("the patch %s, want %s", got, want)
	}
	if !strings.Contains(out, "removed the DNS name of Kamera_Flur_1 in revision 42; it is derived from the name again\n") ||
		!strings.Contains(out, "dns:        kamera-flur-1.lab.internal -> 10.10.0.11\n") {
		t.Errorf("%s", out)
	}

	f = newDeviceGateway(t)
	code, _, errb = f.run("device", "set", "Kamera_Flur_1")
	if code != ExitError || !strings.Contains(errb, "--dns-name") || len(f.calls()) != 0 {
		t.Errorf("%d %s %v", code, errb, f.calls())
	}
	if code, _, _ = f.run("device", "set", "--dns-name", "cam"); code != ExitError || len(f.calls()) != 0 {
		t.Errorf("set without a device: %d %v", code, f.calls())
	}
}

// Only a configured device has a dns_name: a discovered device is adopted first, the name of a WireGuard client follows its
// name, and a probe has none. Nothing is changed.
func TestADiscoveredDeviceOrAClientCannotGetADNSName(t *testing.T) {
	for ref, want := range map[string]string{
		foundID:    "adopt it first",
		"phone":    "WireGuard client: its DNS name follows its name",
		"ci-probe": "a probe has no DNS name",
		"ghost":    "no device ghost",
	} {
		f := newDeviceGateway(t)
		code, _, errb := f.run("device", "set", ref, "--dns-name", "cam")
		if code != ExitError || !strings.Contains(errb, want) || len(f.writes()) != 0 {
			t.Errorf("%s: %d %q %v", ref, code, errb, f.writes())
		}
	}
}

// A label the gateway refuses ends the command with 2 and the gateway's reasons; a revision whose apply is refused is
// deleted again, so no candidate is left behind.
func TestARefusedDNSNameShowsTheGatewaysMessage(t *testing.T) {
	f := newDeviceGateway(t)
	f.refuseCreate = true
	code, out, errb := f.run("device", "set", "Kamera_Flur_1", "--dns-name", "cam")
	if code != ExitError || out != "" || !strings.Contains(errb, "422 validation_failed") ||
		!strings.Contains(errb, "/devices/"+camID+"/dns_name: cam.lab.internal is the name of esp32-42 too; set another dns_name") {
		t.Errorf("%d %q %s", code, out, errb)
	}
	if w := f.writes(); strings.Join(w, ",") != "POST /revisions" {
		t.Errorf("a refused candidate is not made, nothing to delete: %v", w)
	}

	f = newDeviceGateway(t)
	f.refuseApply = true
	code, _, errb = f.run("device", "set", "Kamera_Flur_1", "--dns-name", "cam")
	if code != ExitError || !strings.Contains(errb, "the compiler refuses the revision") {
		t.Errorf("%d %s", code, errb)
	}
	if w := f.writes(); strings.Join(w, ",") != "POST /revisions,POST /revisions/42/apply,DELETE /revisions/42" {
		t.Errorf("the candidate is deleted: %v", w)
	}
}

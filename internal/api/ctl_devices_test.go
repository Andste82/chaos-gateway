package api_test

import (
	"strings"
	"testing"
)

// #166: `chaosctl device show` and `device set --dns-name` against the API on the simulated kernel with the real engine (the
// gateway of the checks' tests: the configured device esp32-42 on IoT at 10.10.0.31). set makes a revision and applies it,
// and the DNS proxy's configuration has the new name a moment later. The flags and the patches they become are in
// internal/ctl/device_test.go.

// ctlDevZoneRecords is the records of the zone domain in the DNS proxy's configuration, name to addresses, read with the
// service token.
func ctlDevZoneRecords(t *testing.T, g *gw, service, domain string) map[string][]any {
	t.Helper()
	admin := g.token
	g.token = service
	defer func() { g.token = admin }()
	cfg := g.do("GET", "/internal/dns/config", nil, nil, nil).json(t)
	zones, _ := cfg["zones"].([]any)
	for _, z := range zones {
		zone := z.(map[string]any)
		if zone["domain"] != domain {
			continue
		}
		out := map[string][]any{}
		for _, r := range zone["records"].([]any) {
			rec := r.(map[string]any)
			out[rec["name"].(string)] = rec["addresses"].([]any)
		}
		return out
	}
	t.Fatalf("the DNS configuration has no zone %s: %v", domain, cfg["zones"])
	return nil
}

func TestChaosctlSetsADNSNameAndTheProxyConfigurationHasIt(t *testing.T) {
	g, _, service := ctlGateway(t)
	id := g.mustPatch(map[string]any{"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.internal"}}}})
	if r := g.apply(id); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	// show by name and by UUID: the name derived from the device's name, answered with the address the gateway sees
	for _, ref := range []string{"ESP32-42", espID} {
		r := g.ctl("device", "show", ref)
		if r.code != 0 || !strings.Contains(r.out, "network:    IoT\n") || !strings.Contains(r.out, "dns label:  esp32-42 (derived from the name)\n") ||
			!strings.Contains(r.out, "dns:        esp32-42.lab.internal -> 10.10.0.31\n") {
			t.Errorf("show %s: %+v", ref, r)
		}
	}
	if recs := ctlDevZoneRecords(t, g, service, "lab.internal"); len(recs["esp32-42.lab.internal"]) != 1 || recs["esp32-42.lab.internal"][0] != "10.10.0.31" {
		t.Errorf("the derived name: %v", recs)
	}

	before := g.do("GET", "/revisions/active", nil, nil, nil).json(t)["id"].(float64)
	r := g.ctl("device", "set", "esp32-42", "--dns-name", "cam")
	if r.code != 0 || !strings.Contains(r.out, "set the DNS name of esp32-42 to cam in revision") || !strings.Contains(r.out, "dns:        cam.lab.internal -> 10.10.0.31\n") {
		t.Fatalf("set: %+v", r)
	}
	cfg := g.do("GET", "/revisions/active", nil, nil, nil).json(t)
	if cfg["id"].(float64) != before+1 {
		t.Errorf("one revision more: %v after %v", cfg["id"], before)
	}
	if dev := sub(sub(sub(cfg, "configuration"), "devices"), espID); dev["dns_name"] != "cam" || dev["name"] != "esp32-42" {
		t.Errorf("the device: %v", dev)
	}
	recs := ctlDevZoneRecords(t, g, service, "lab.internal")
	if len(recs["cam.lab.internal"]) != 1 || recs["cam.lab.internal"][0] != "10.10.0.31" || recs["esp32-42.lab.internal"] != nil {
		t.Errorf("the proxy's zone after set: %v", recs)
	}
	if recs["gw.lab.internal"] == nil {
		t.Errorf("the gateway is gw in the zone: %v", recs)
	}

	// the gateway refuses its own name: 2 with the reason, and the configuration stays
	if r := g.ctl("device", "set", "esp32-42", "--dns-name", "gw"); r.code != 2 || !strings.Contains(r.err, "/devices/"+espID+"/dns_name: gw.lab.internal is the gateway's own name") {
		t.Errorf("gw: %+v", r)
	}
	if got := g.do("GET", "/revisions/active", nil, nil, nil).json(t)["id"].(float64); got != before+1 {
		t.Errorf("a refused name made a revision: %v", got)
	}

	// an empty label removes it: the name is derived again
	r = g.ctl("device", "set", espID, "--dns-name", "")
	if r.code != 0 || !strings.Contains(r.out, "dns:        esp32-42.lab.internal -> 10.10.0.31\n") {
		t.Fatalf("remove: %+v", r)
	}
	if dev := sub(sub(sub(g.do("GET", "/revisions/active", nil, nil, nil).json(t), "configuration"), "devices"), espID); dev["dns_name"] != nil {
		t.Errorf("the dns_name is gone: %v", dev)
	}
	if recs := ctlDevZoneRecords(t, g, service, "lab.internal"); recs["esp32-42.lab.internal"] == nil || recs["cam.lab.internal"] != nil {
		t.Errorf("the proxy's zone after the removal: %v", recs)
	}
}

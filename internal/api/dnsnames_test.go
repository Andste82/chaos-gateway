package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/Andste82/chaos-gateway/internal/api"
	"github.com/Andste82/chaos-gateway/internal/dnsproxy"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/kea"
	"github.com/Andste82/chaos-gateway/internal/linux"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// The gateway's own DNS names through the API (issue #166, plan §2.6): the zones in the DNS proxy's configuration, the
// devices' names in the device views and in explain, and the checks of a revision.

const (
	dnsCamID  = "cccccccc-1111-4111-8111-cccccccccccc"
	dnsCamMAC = "02:00:00:00:00:11"
)

// dnsLabGateway is dhcpGateway with the domain lab.internal on IoT and the device Kamera_Flur_1 of IoT next to
// esp32-42.
func dnsLabGateway(t *testing.T) *gw {
	t.Helper()
	g := dhcpGateway(t)
	id := g.mustPatch(map[string]any{
		"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.internal"}}},
		"devices": map[string]any{dnsCamID: map[string]any{"name": "Kamera_Flur_1", "network": iotID,
			"identifiers": map[string]any{"macs": []any{dnsCamMAC}}}},
	})
	if r := g.apply(id); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	return g
}

// dnsApply makes a revision of the patch and applies it.
func dnsApply(t *testing.T, g *gw, patch map[string]any) {
	t.Helper()
	if r := g.apply(g.mustPatch(patch)); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

// dnsServiceConfig reads the DNS proxy's configuration with the service token.
func dnsServiceConfig(t *testing.T, g *gw) map[string]any {
	t.Helper()
	r := dnsServiceConfigResponse(t, g)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	return r.json(t)
}

// dnsServiceConfigResponse asks for the DNS proxy's configuration with the service token, as the proxy does.
func dnsServiceConfigResponse(t *testing.T, g *gw) resp {
	t.Helper()
	file := filepath.Join(t.TempDir(), "service-token")
	if err := g.au.EnsureServiceToken(file); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(file)
	admin := g.token
	g.token = strings.TrimSpace(string(raw))
	defer func() { g.token = admin }()
	return g.do("GET", "/internal/dns/config", nil, nil, nil)
}

// dnsZone returns the zone of the domain in the proxy's configuration as name → addresses, nil without it.
func dnsZone(cfg map[string]any, domain string) map[string]string {
	zones, _ := cfg["zones"].([]any)
	for _, z := range zones {
		zm := z.(map[string]any)
		if zm["domain"] != domain {
			continue
		}
		out := map[string]string{}
		for _, r := range zm["records"].([]any) {
			rm := r.(map[string]any)
			var as []string
			for _, a := range rm["addresses"].([]any) {
				as = append(as, a.(string))
			}
			out[rm["name"].(string)] = strings.Join(as, ",")
		}
		return out
	}
	return nil
}

// dnsReverse returns the reverse names of the proxy's configuration as address → name.
func dnsReverse(cfg map[string]any) map[string]string {
	out := map[string]string{}
	rev, _ := cfg["reverse"].([]any)
	for _, r := range rev {
		rm := r.(map[string]any)
		out[rm["address"].(string)] = rm["name"].(string)
	}
	return out
}

// dnsDeviceDNS returns the dns object of a device view, nil without one.
func dnsDeviceDNS(t *testing.T, g *gw, ref string) map[string]any {
	t.Helper()
	d := g.do("GET", "/devices/"+ref, nil, nil, nil).json(t)
	m, _ := d["dns"].(map[string]any)
	return m
}

// dnsKeaSubnet is the Kea subnet id of IoT.
func dnsKeaSubnet(t *testing.T, g *gw) int {
	t.Helper()
	for id, n := range g.e.Snapshot().KeaNetworks {
		if n == iotID {
			return id
		}
	}
	t.Fatal("no Kea subnet of IoT")
	return 0
}

// dnsPreviewWarnings previews a revision and returns its warnings of the code.
func dnsPreviewWarnings(t *testing.T, g *gw, id int64, code string) []map[string]any {
	t.Helper()
	pv := g.do("POST", "/revisions/"+itoa(id)+"/preview", nil, nil, nil)
	if pv.Status != 200 {
		t.Fatalf("%d %s", pv.Status, pv.Body)
	}
	var out []map[string]any
	for _, x := range pv.json(t)["warnings"].([]any) {
		if m := x.(map[string]any); m["code"] == code {
			out = append(out, m)
		}
	}
	return out
}

func TestTheDNSConfigurationHasAZonePerDomainWithTheGatewayAndTheDevices(t *testing.T) {
	g := dnsLabGateway(t)
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC)})
	g.observe()
	cfg := dnsServiceConfig(t, g)
	zone := dnsZone(cfg, "lab.internal")
	want := map[string]string{
		"gw.lab.internal":            "10.10.0.1",
		"kamera-flur-1.lab.internal": "10.10.0.11", // derived from Kamera_Flur_1
	}
	if len(zone) != len(want) {
		t.Errorf("zone %v, want %v (esp32-42 has no address: no record)", zone, want)
	}
	for name, a := range want {
		if zone[name] != a {
			t.Errorf("%s = %q, want %s", name, zone[name], a)
		}
	}
	if rev := dnsReverse(cfg); rev["10.10.0.11"] != "kamera-flur-1.lab.internal" || rev["10.10.0.1"] != "gw.lab.internal" || len(rev) != 2 {
		t.Errorf("reverse %v", rev)
	}
	// the only domain is IoT's
	if zs := cfg["zones"].([]any); len(zs) != 1 {
		t.Errorf("zones %v", zs)
	}
	// without a domain the document still has both lists, empty
	g2 := dhcpGateway(t)
	cfg2 := dnsServiceConfig(t, g2)
	if zs, ok := cfg2["zones"].([]any); !ok || len(zs) != 0 {
		t.Errorf("zones without a domain: %v", cfg2["zones"])
	}
	if rs, ok := cfg2["reverse"].([]any); !ok || len(rs) != 0 {
		t.Errorf("reverse without a domain: %v", cfg2["reverse"])
	}
}

// After a start the engine has the configuration, and so the zones, before its first observation, while the identity
// is still empty: a document from then would have no record for a device known by its lease or its neighbor entry,
// and the proxy would answer its name NXDOMAIN, which the clients cache. The API holds the document back until the
// first observation (a proxy that outlived the restart keeps its configuration), at most for dnsHoldBack.
func TestTheDNSConfigurationWaitsForTheFirstObservationAfterAStart(t *testing.T) {
	defer api.SetDNSPoll(300*time.Millisecond, 20*time.Millisecond)()
	g := dnsLabGateway(t)
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC)})
	if n := g.e.Snapshot().Observations; n != 0 {
		t.Fatalf("the test needs a gateway without an observation: %d", n)
	}
	if r := dnsServiceConfigResponse(t, g); r.Status != 204 {
		t.Fatalf("before the first observation: %d %s, want 204 (the proxy keeps what it has)", r.Status, r.Body)
	}
	g.observe()
	if got := dnsZone(dnsServiceConfig(t, g), "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.11" {
		t.Errorf("after the first observation: kamera-flur-1.lab.internal = %q", got)
	}

	// an engine that cannot observe does not leave the proxy without a configuration: after dnsHoldBack it gets the
	// zones without the names it does not know
	defer api.SetDNSHoldBack(0)()
	g2 := dnsLabGateway(t)
	cfg := dnsServiceConfig(t, g2)
	if zone := dnsZone(cfg, "lab.internal"); zone["gw.lab.internal"] != "10.10.0.1" || zone["kamera-flur-1.lab.internal"] != "" {
		t.Errorf("after the hold-back: %v", zone)
	}
	// a configuration without a zone has nothing to hold back
	defer api.SetDNSHoldBack(time.Hour)()
	if r := dnsServiceConfigResponse(t, dhcpGateway(t)); r.Status != 200 {
		t.Errorf("without a zone: %d %s", r.Status, r.Body)
	}
}

// The engine's first observation after a start may come while Kea's control socket is not up yet: it has no leases, so
// a device known only by its lease has no record in it. It does not end the hold-back, which exists for exactly that
// device; the first observation that has read the leases does.
func TestAFirstObservationWithoutTheLeasesDoesNotEndTheHoldBack(t *testing.T) {
	defer api.SetDNSPoll(300*time.Millisecond, 20*time.Millisecond)()
	g := dnsLabGateway(t)
	g.dhcp.set(kea.Lease{IP: "10.10.0.150", MAC: dnsCamMAC, SubnetID: dnsKeaSubnet(t, g), ValidLft: 600, CLTT: time.Now().Unix()})
	g.dhcp.setLeasesErr(errors.New("kea: connection refused"))
	g.observe()
	if r := dnsServiceConfigResponse(t, g); r.Status != 204 {
		t.Fatalf("after an observation without the leases: %d %s, want 204 (the proxy keeps what it has)", r.Status, r.Body)
	}
	g.dhcp.setLeasesErr(nil)
	g.observe()
	if got := dnsZone(dnsServiceConfig(t, g), "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.150" {
		t.Errorf("after the first observation with the leases: kamera-flur-1.lab.internal = %q", got)
	}
}

func TestTheZoneFollowsANewLeaseWithANewGeneration(t *testing.T) {
	g := dnsLabGateway(t)
	sid := dnsKeaSubnet(t, g)
	g.dhcp.set(kea.Lease{IP: "10.10.0.150", MAC: dnsCamMAC, SubnetID: sid, ValidLft: 600, CLTT: time.Now().Unix()})
	g.observe()
	before := dnsServiceConfig(t, g)
	if got := dnsZone(before, "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.150" {
		t.Fatalf("with the first lease: %q", got)
	}
	// the device renews and gets another address: the next observation moves its name, without an apply
	rev := g.activeID()
	g.dhcp.set(kea.Lease{IP: "10.10.0.151", MAC: dnsCamMAC, SubnetID: sid, ValidLft: 600, CLTT: time.Now().Unix()})
	g.observe()
	after := dnsServiceConfig(t, g)
	if got := dnsZone(after, "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.151" {
		t.Errorf("with the new lease: %q", got)
	}
	if after["generation"].(float64) <= before["generation"].(float64) {
		t.Errorf("the generation did not move: %v → %v", before["generation"], after["generation"])
	}
	if rev2 := dnsReverse(after); rev2["10.10.0.151"] != "kamera-flur-1.lab.internal" || rev2["10.10.0.150"] != "" {
		t.Errorf("reverse %v", rev2)
	}
	if g.activeID() != rev {
		t.Errorf("an apply was made: revision %d → %d", rev, g.activeID())
	}
	// the same content keeps the generation, through another observation too
	g.observe()
	if again := dnsServiceConfig(t, g); again["generation"] != after["generation"] {
		t.Errorf("the generation moved without a change: %v → %v", after["generation"], again["generation"])
	}
}

func TestTheZoneFollowsTheFixedIP(t *testing.T) {
	g := dnsLabGateway(t)
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC)})
	g.observe()
	dnsApply(t, g, map[string]any{"devices": map[string]any{dnsCamID: map[string]any{"fixed_ip": "10.10.0.42"}}})
	g.observe()
	if got := dnsZone(dnsServiceConfig(t, g), "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.42" {
		t.Errorf("with a fixed IP: %q, want the reservation", got)
	}
	if d := dnsDeviceDNS(t, g, dnsCamID); d["address"] != "10.10.0.42" || d["status"] != "resolves" {
		t.Errorf("device view %v", d)
	}
	// without it, the observed address again
	dnsApply(t, g, map[string]any{"devices": map[string]any{dnsCamID: map[string]any{"fixed_ip": nil}}})
	g.observe()
	if got := dnsZone(dnsServiceConfig(t, g), "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.11" {
		t.Errorf("without the fixed IP: %q", got)
	}
}

func TestAWireGuardNetworkHasItsStaticEntriesAndItsZone(t *testing.T) {
	g := dhcpGateway(t)
	dnsApply(t, g, map[string]any{"networks": map[string]any{hubID: map[string]any{"dns": map[string]any{
		"domain": "vpn.internal",
		"static_entries": []any{
			map[string]any{"name": "nas.vpn.internal", "addresses": []any{"10.99.0.50"}},
			map[string]any{"name": "printer.lab", "addresses": []any{"10.99.0.51"}},
		},
	}}}})
	g.observe()
	cfg := dnsServiceConfig(t, g)
	var hub map[string]any
	for _, n := range cfg["networks"].([]any) {
		if n.(map[string]any)["network"] == hubID {
			hub = n.(map[string]any)
		}
	}
	if hub == nil {
		t.Fatalf("no network of the hub: %v", cfg["networks"])
	}
	se, _ := hub["static_entries"].([]any)
	if len(se) != 2 || se[1].(map[string]any)["name"] != "printer.lab" {
		t.Errorf("the hub's static entries: %v", hub)
	}
	zone := dnsZone(cfg, "vpn.internal")
	for name, want := range map[string]string{
		"gw.vpn.internal":  "10.99.0.1",
		"ra.vpn.internal":  "10.99.0.2", // the client rA, at its tunnel address
		"nas.vpn.internal": "10.99.0.50",
	} {
		if zone[name] != want {
			t.Errorf("%s = %q, want %s (zone %v)", name, zone[name], want, zone)
		}
	}
	if _, ok := zone["printer.lab"]; ok {
		t.Errorf("a static entry outside the domain is a record of the zone: %v", zone)
	}
	if d := dnsDeviceDNS(t, g, "rA"); d["fqdn"] != "ra.vpn.internal" || d["status"] != "resolves" || d["address"] != "10.99.0.2" || d["network"] != hubID {
		t.Errorf("the client's view: %v", d)
	}
}

func TestTheDeviceViewShowsTheDNSNameAndItsAddress(t *testing.T) {
	g := dnsLabGateway(t)
	const (
		sensorID = "dddddddd-1111-4111-8111-dddddddddddd"
		farID    = "eeeeeeee-1111-4111-8111-eeeeeeeeeeee"
	)
	dnsApply(t, g, map[string]any{
		"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.internal",
			"static_entries": []any{map[string]any{"name": "esp32-42.lab.internal", "addresses": []any{"10.10.0.77"}}}}}},
		"devices": map[string]any{
			sensorID: map[string]any{"name": "sensor-9", "dns_name": "sensor", "network": iotID, "identifiers": map[string]any{"macs": []any{"02:00:00:00:00:99"}}},
			farID:    map[string]any{"name": "far", "network": iotID, "identifiers": map[string]any{"ipv4": []any{"10.60.0.5"}}},
		},
	})
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC), nb("10.10.0.31", "02:00:00:00:00:31"), nb("10.10.0.50", "02:00:00:00:00:aa")})
	g.observe()
	for _, c := range []struct {
		ref              string
		status, fqdn, ad string
		derived          bool
	}{
		{"Kamera_Flur_1", "resolves", "kamera-flur-1.lab.internal", "10.10.0.11", true},
		{"esp32-42", "shadowed", "esp32-42.lab.internal", "10.10.0.31", true}, // the static entry has the name
		{"sensor-9", "no_address", "sensor.lab.internal", "", false},
		{"far", "outside_network", "far.lab.internal", "", true},
		{"rA", "no_domain", "", "", true}, // the hub has no domain
	} {
		d := dnsDeviceDNS(t, g, c.ref)
		if d == nil || d["status"] != c.status || d["derived"] != c.derived {
			t.Errorf("%s: %v, want status %s", c.ref, d, c.status)
			continue
		}
		if fqdn, _ := d["fqdn"].(string); fqdn != c.fqdn {
			t.Errorf("%s: fqdn %q, want %q", c.ref, fqdn, c.fqdn)
		}
		if ad, _ := d["address"].(string); ad != c.ad {
			t.Errorf("%s: address %q, want %q", c.ref, ad, c.ad)
		}
	}
	// the list carries it too
	for _, it := range g.do("GET", "/devices?origin=configured", nil, nil, nil).json(t)["items"].([]any) {
		if m := it.(map[string]any); m["id"] == dnsCamID && m["dns"].(map[string]any)["fqdn"] != "kamera-flur-1.lab.internal" {
			t.Errorf("list %v", m)
		}
	}
	// a discovered device has no name
	if d := dnsDeviceDNS(t, g, engine.DeviceID("02:00:00:00:00:aa")); d != nil {
		t.Errorf("a discovered device: %v", d)
	}
	// the name of a revision that is not active is not shown: it is what the proxy answers now
	cand := g.mustPatch(map[string]any{"devices": map[string]any{dnsCamID: map[string]any{"dns_name": "cam"}}})
	d := g.do("GET", "/devices/"+dnsCamID+"?revision="+itoa(cand), nil, nil, nil).json(t)
	if d["dns"] != nil {
		t.Errorf("a candidate's view: %v", d["dns"])
	}
}

func TestExplainNamesTheSourceDevicesDNSName(t *testing.T) {
	g := dnsLabGateway(t)
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC)})
	g.observe()
	ex := g.do("GET", "/explain?device=Kamera_Flur_1&dst=203.0.113.10&protocol=tcp&port=443", nil, nil, nil).json(t)
	src := ex["source"].(map[string]any)["device"].(map[string]any)
	d, _ := src["dns"].(map[string]any)
	if src["id"] != dnsCamID || d == nil || d["fqdn"] != "kamera-flur-1.lab.internal" || d["status"] != "resolves" || d["address"] != "10.10.0.11" {
		t.Errorf("source %v", src)
	}
	// the destination is no device's
	if dst := ex["destination"].(map[string]any); dst["device"] != nil || dst["resolved"] != nil {
		t.Errorf("destination %v", dst)
	}
}

func TestExplainResolvesADeviceNameAsDestinationFromItsZone(t *testing.T) {
	g := dnsLabGateway(t)
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC), nb("10.10.0.31", "02:00:00:00:00:31")})
	g.observe()
	ex := g.do("GET", "/explain?device=esp32-42&dst=kamera-flur-1.lab.internal&protocol=tcp&port=554", nil, nil, nil).json(t)
	dst := ex["destination"].(map[string]any)
	res, _ := dst["resolved"].([]any)
	if dst["hostname"] != "kamera-flur-1.lab.internal" || len(res) != 1 || res[0] != "10.10.0.11" {
		t.Fatalf("destination %v", dst)
	}
	dev, _ := dst["device"].(map[string]any)
	if dev == nil || dev["id"] != dnsCamID || dev["name"] != "Kamera_Flur_1" || dev["dns"].(map[string]any)["status"] != "resolves" {
		t.Errorf("destination device %v", dst["device"])
	}
	// judged as traffic to the address: inside IoT the bridge switches it, and the route is the kernel's
	acc := ex["access"].(map[string]any)
	if strings.Contains(acc["reason"].(string), "cannot be placed") || ex["route"] == nil {
		t.Errorf("not judged with the address: %v, route %v", acc, ex["route"])
	}

	// a name of the zone without a record: resolved is empty, and the reason says NXDOMAIN
	r := g.do("GET", "/explain?device=esp32-42&dst=unknown.lab.internal", nil, nil, nil)
	if !strings.Contains(string(r.Body), `"resolved":[]`) {
		t.Errorf("resolved is not an empty list: %s", r.Body)
	}
	ex = r.json(t)
	if reason := ex["access"].(map[string]any)["reason"].(string); !strings.Contains(reason, "unknown.lab.internal is not in the zone lab.internal (NXDOMAIN)") {
		t.Errorf("reason %q", reason)
	}
	// a name outside every zone is not judged, as before
	ex = g.do("GET", "/explain?device=esp32-42&dst=example.test", nil, nil, nil).json(t)
	if dst := ex["destination"].(map[string]any); dst["resolved"] != nil || dst["device"] != nil || ex["route"] != nil {
		t.Errorf("a name outside every zone: %v", ex)
	}
}

func TestThePreviewWarnsAboutADomainOutsideThePrivateOnes(t *testing.T) {
	g := dhcpGateway(t)
	for domain, code := range map[string]string{"lab.testbed": "domain_not_private", "lab": "domain_is_top_level"} {
		id := g.mustPatch(map[string]any{"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": domain}}}})
		ws := dnsPreviewWarnings(t, g, id, code)
		if len(ws) != 1 || ws[0]["path"] != "/networks/"+iotID+"/dns/domain" || !strings.Contains(ws[0]["message"].(string), domain) {
			t.Errorf("%s: warnings %v", domain, ws)
		}
		if r := g.do("DELETE", "/revisions/"+itoa(id), nil, nil, nil); r.Status != 204 {
			t.Fatalf("discard: %d %s", r.Status, r.Body)
		}
	}
	// a domain under .internal does not warn, and a warning does not stop the apply
	id := g.mustPatch(map[string]any{"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.internal"}}}})
	for _, code := range []string{"domain_not_private", "domain_is_top_level"} {
		if ws := dnsPreviewWarnings(t, g, id, code); len(ws) != 0 {
			t.Errorf("lab.internal: %v", ws)
		}
	}
	if r := g.apply(id); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	id = g.mustPatch(map[string]any{"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.testbed"}}}})
	if r := g.apply(id); r.Status != 200 {
		t.Errorf("a warning stopped the apply: %d %s", r.Status, r.Body)
	}
}

// A configured device without a network is named in the network it is seen in: the validation cannot know whether its
// name is taken there, the preview warns from what the gateway observes now (the stated deviation of #166).
func TestThePreviewWarnsAboutAnObservedDeviceWhoseDNSNameIsTaken(t *testing.T) {
	g := dnsLabGateway(t)
	const mac = "02:00:00:00:00:aa"
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC), nb("10.10.0.50", mac)})
	g.observe()
	disc := engine.DeviceID(mac)
	// adopted without a network, with the name of Kamera_Flur_1
	id := g.mustPatch(map[string]any{"devices": map[string]any{disc: map[string]any{"name": "cam2", "dns_name": "kamera-flur-1",
		"identifiers": map[string]any{"macs": []any{mac}}}}})
	ws := dnsPreviewWarnings(t, g, id, "dns_name_taken")
	if len(ws) != 1 || ws[0]["path"] != "/devices/"+disc+"/dns_name" || !strings.Contains(ws[0]["message"].(string), "Kamera_Flur_1") {
		t.Fatalf("warnings %v", ws)
	}
	if r := g.apply(id); r.Status != 200 {
		t.Fatalf("a warning stopped the apply: %d %s", r.Status, r.Body)
	}
	g.observe()
	d := dnsDeviceDNS(t, g, disc)
	if d["status"] != "taken" || d["taken_by"] != dnsCamID || d["network"] != iotID {
		t.Errorf("the adopted device: %v", d)
	}
	if got := dnsZone(dnsServiceConfig(t, g), "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.11" {
		t.Errorf("the name went to the other device: %q", got)
	}
	// with a name of its own the warning is gone
	id = g.mustPatch(map[string]any{"devices": map[string]any{disc: map[string]any{"dns_name": "cam2"}}})
	if ws := dnsPreviewWarnings(t, g, id, "dns_name_taken"); len(ws) != 0 {
		t.Errorf("warnings %v", ws)
	}
}

// A device the candidate adds is placed where its MAC address is seen now, so the preview warns when it would take the
// name of a device that resolves today: it has the lower UUID and wins among the devices placed by observation, and
// the other one loses its name with the apply.
func TestThePreviewWarnsWhenANewDeviceWouldTakeTheNameOfAnObservedOne(t *testing.T) {
	const (
		oldID  = "ffffffff-2222-4222-8222-ffffffffffff"
		newID  = "aaaaaaaa-2222-4222-8222-aaaaaaaaaaaa"
		oldMAC = "02:00:00:00:00:b2"
		newMAC = "02:00:00:00:00:b1"
	)
	g := dnsLabGateway(t)
	dnsApply(t, g, map[string]any{"devices": map[string]any{oldID: map[string]any{"name": "cam",
		"identifiers": map[string]any{"macs": []any{oldMAC}}}}})
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.71", newMAC), nb("10.10.0.72", oldMAC)})
	g.observe()
	if got := dnsZone(dnsServiceConfig(t, g), "lab.internal")["cam.lab.internal"]; got != "10.10.0.72" {
		t.Fatalf("before: cam.lab.internal = %q", got)
	}
	// a new device (not the discovered one's UUID) with the MAC seen at 10.10.0.71, no network, the label cam (Cam_)
	id := g.mustPatch(map[string]any{"devices": map[string]any{newID: map[string]any{"name": "Cam_",
		"identifiers": map[string]any{"macs": []any{newMAC}}}}})
	ws := dnsPreviewWarnings(t, g, id, "dns_name_taken")
	if len(ws) != 1 || ws[0]["path"] != "/devices/"+oldID+"/name" || !strings.Contains(ws[0]["message"].(string), `"Cam_"`) {
		t.Fatalf("warnings %v, want dns_name_taken at the device that loses its name", ws)
	}
	if r := g.apply(id); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	g.observe()
	if got := dnsZone(dnsServiceConfig(t, g), "lab.internal")["cam.lab.internal"]; got != "10.10.0.71" {
		t.Errorf("after the apply: cam.lab.internal = %q, the new device's address as the preview said", got)
	}
	if d := dnsDeviceDNS(t, g, oldID); d["status"] != "taken" || d["taken_by"] != newID {
		t.Errorf("the old device: %v", d)
	}
}

// A static entry that has the name of a device without a network, where it is seen now, wins; the preview warns
// at the entry as it does for a device with a network.
func TestThePreviewWarnsWhenAStaticEntryShadowsAnObservedDevice(t *testing.T) {
	const (
		sensorID  = "eeeeeeee-2222-4222-8222-eeeeeeeeeeee"
		sensorMAC = "02:00:00:00:00:b3"
	)
	g := dnsLabGateway(t)
	dnsApply(t, g, map[string]any{"devices": map[string]any{sensorID: map[string]any{"name": "sensor",
		"identifiers": map[string]any{"macs": []any{sensorMAC}}}}})
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.73", sensorMAC)})
	g.observe()
	if d := dnsDeviceDNS(t, g, sensorID); d["status"] != "resolves" || d["network"] != iotID {
		t.Fatalf("sensor (no network, seen in IoT): %v", d)
	}
	id := g.mustPatch(map[string]any{"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.internal",
		"static_entries": []any{map[string]any{"name": "sensor.lab.internal", "addresses": []any{"10.10.0.200"}}}}}}})
	ws := dnsPreviewWarnings(t, g, id, "static_entry_shadows_device")
	if len(ws) != 1 || ws[0]["path"] != "/networks/"+iotID+"/dns/static_entries/0/name" || !strings.Contains(ws[0]["message"].(string), `"sensor"`) {
		t.Errorf("warnings %v", ws)
	}
}

func TestTheSameDomainOnTwoNetworksIsRefusedWith422(t *testing.T) {
	g := dhcpGateway(t)
	wantRefused := func(patch map[string]any, path, code string) {
		t.Helper()
		g.badRequest = true // deliberately invalid
		defer func() { g.badRequest = false }()
		r := g.patch(patch)
		if r.Status != 422 || r.code(t) != "validation_failed" {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		for _, e := range r.json(t)["errors"].([]any) {
			if m := e.(map[string]any); m["path"] == path && m["code"] == code {
				return
			}
		}
		t.Errorf("no %s at %s: %s", code, path, r.Body)
	}
	dom := func(d string) map[string]any { return map[string]any{"dns": map[string]any{"domain": d}} }
	// the hub's UUID sorts after IoT's: the error is the hub's
	wantRefused(map[string]any{"networks": map[string]any{iotID: dom("lab.internal"), hubID: dom("lab.internal")}},
		"/networks/"+hubID+"/dns/domain", "duplicate_domain")
	wantRefused(map[string]any{"networks": map[string]any{iotID: dom("lab.internal"), hubID: dom("vpn.lab.internal")}},
		"/networks/"+hubID+"/dns/domain", "nested_domain")
	wantRefused(map[string]any{"networks": map[string]any{iotID: dom("lab.local")}}, "/networks/"+iotID+"/dns/domain", "reserved_domain")
	// two devices of a domain with one name
	wantRefused(map[string]any{
		"networks": map[string]any{iotID: dom("lab.internal")},
		"devices":  map[string]any{dnsCamID: map[string]any{"name": "cam", "dns_name": "esp32-42", "network": iotID}},
	}, "/devices/"+dnsCamID+"/dns_name", "duplicate_dns_name")
}

// A static entry with the name of a device wins (issue #166): the zone holds the entry's address, the device's name is
// shadowed, the preview says so, and the DNS proxy given the API's document answers the entry for a client of any
// network.
func TestAStaticEntryWinsOverADeviceName(t *testing.T) {
	g := dnsLabGateway(t)
	g.k.SetNeighbors([]linux.Neighbor{nb("10.10.0.11", dnsCamMAC)})
	g.observe()
	patch := map[string]any{"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.internal",
		"static_entries": []any{map[string]any{"name": "Kamera-Flur-1.lab.internal", "addresses": []any{"10.10.0.200"}}}}}}}
	id := g.mustPatch(patch)
	ws := dnsPreviewWarnings(t, g, id, "static_entry_shadows_device")
	if len(ws) != 1 || ws[0]["path"] != "/networks/"+iotID+"/dns/static_entries/0/name" || !strings.Contains(ws[0]["message"].(string), "Kamera_Flur_1") {
		t.Errorf("warnings %v", ws)
	}
	if r := g.apply(id); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	g.observe()
	cfg := dnsServiceConfig(t, g)
	if got := dnsZone(cfg, "lab.internal")["kamera-flur-1.lab.internal"]; got != "10.10.0.200" {
		t.Errorf("the zone's record %q, want the static entry", got)
	}
	if rev := dnsReverse(cfg); rev["10.10.0.11"] != "" || rev["10.10.0.200"] != "" {
		t.Errorf("reverse %v: a shadowed device and a static entry have no PTR", rev)
	}
	if d := dnsDeviceDNS(t, g, dnsCamID); d["status"] != "shadowed" {
		t.Errorf("device %v", d)
	}

	ask := dnsRunProxy(t, cfg)
	for _, name := range []string{"kamera-flur-1.lab.internal", "KAMERA-FLUR-1.lab.internal"} {
		r := ask(name, dns.TypeA)
		if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "10.10.0.200" {
			t.Errorf("%s: %v", name, r)
		}
	}
	if r := ask("gw.lab.internal", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "10.10.0.1" {
		t.Errorf("gw.lab.internal: %v", r)
	}
	if r := ask("unknown.lab.internal", dns.TypeA); r.Rcode != dns.RcodeNameError {
		t.Errorf("unknown.lab.internal: %v", r)
	}
}

// dnsRunProxy runs a DNS proxy on the loopback with the API's document and returns a function that asks it. Its
// upstream answers nothing, so a name that goes upstream gets SERVFAIL.
func dnsRunProxy(t *testing.T, doc map[string]any) func(name string, qtype uint16) *dns.Msg {
	t.Helper()
	raw, _ := json.Marshal(doc)
	var cfg model.DnsServiceConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Upstream = nil
	p := dnsproxy.New(dnsproxy.Options{Timeout: time.Second})
	p.SetConfig(&cfg)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.ServeOn(ctx, pc, ln) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-p.Ready():
	case err := <-done:
		t.Fatalf("the proxy does not listen: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy does not listen")
	}
	return func(name string, qtype uint16) *dns.Msg {
		t.Helper()
		m := new(dns.Msg)
		m.SetQuestion(dns.Fqdn(name), qtype)
		r, _, err := (&dns.Client{Net: "udp", Timeout: 3 * time.Second}).Exchange(m, addr)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r
	}
}

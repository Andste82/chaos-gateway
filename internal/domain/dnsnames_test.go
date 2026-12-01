package domain

import (
	"net/netip"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// The level 0 tests of the gateway's DNS names (issue #166): the label of a device, the plan the DNS
// proxy answers from, and the preview warning about a device placed by observation.

const (
	idCam   = "c0000000-0000-4000-8000-000000000001"
	idCam2  = "c0000000-0000-4000-8000-000000000002"
	idCam3  = "c0000000-0000-4000-8000-000000000003"
	camMAC  = "02:00:00:00:00:11"
	cam2MAC = "02:00:00:00:00:12"
)

// dnsStored is the stored example configuration with the domain lab.internal on the network IoT.
func dnsStored(t *testing.T) *model.Configuration {
	t.Helper()
	cfg := stored(t)
	dnsSetDomain(t, cfg, idIoT, "lab.internal")
	return cfg
}

// dnsChangeNetwork changes the DNS block of a network, LAN or WireGuard, in a Go-built configuration.
func dnsChangeNetwork(t *testing.T, cfg *model.Configuration, nid string, domain *string, static *[]model.DnsStaticEntry) {
	t.Helper()
	n := (*cfg.Networks)[nid]
	disc, _ := n.Discriminator()
	var err error
	switch disc {
	case "lan":
		lan, _ := n.AsLanNetwork()
		if lan.Dns == nil {
			lan.Dns = &model.NetworkDns{}
		}
		if domain != nil {
			lan.Dns.Domain = nilIfEmpty(*domain)
		}
		if static != nil {
			all := append(deref(lan.Dns.StaticEntries), *static...)
			lan.Dns.StaticEntries = &all
		}
		err = n.FromLanNetwork(lan)
	case "wireguard":
		wg, _ := n.AsWireGuardNetwork()
		if wg.Dns == nil {
			wg.Dns = &model.WireGuardNetworkDns{}
		}
		if domain != nil {
			wg.Dns.Domain = nilIfEmpty(*domain)
		}
		if static != nil {
			all := append(deref(wg.Dns.StaticEntries), *static...)
			wg.Dns.StaticEntries = &all
		}
		err = n.FromWireGuardNetwork(wg)
	}
	if err != nil {
		t.Fatal(err)
	}
	(*cfg.Networks)[nid] = n
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// dnsSetDomain sets (or with "" removes) a network's domain.
func dnsSetDomain(t *testing.T, cfg *model.Configuration, nid, domain string) {
	t.Helper()
	dnsChangeNetwork(t, cfg, nid, &domain, nil)
}

// dnsAddStatic adds a static DNS entry to a network.
func dnsAddStatic(t *testing.T, cfg *model.Configuration, nid, name string, addrs ...string) {
	t.Helper()
	dnsChangeNetwork(t, cfg, nid, nil, &[]model.DnsStaticEntry{{Name: name, Addresses: addrs}})
}

// dnsPutDevice stores a configured device; network "" leaves it without one.
func dnsPutDevice(cfg *model.Configuration, id, name, mac, network string, change ...func(*model.Device)) {
	d := model.Device{Name: name}
	if mac != "" {
		d.Identifiers = &model.DeviceIdentifiers{Macs: &[]string{mac}}
	}
	if network != "" {
		d.Network = &network
	}
	for _, c := range change {
		c(&d)
	}
	(*cfg.Devices)[id] = d
}

// dnsChangeDevice changes a configured device in place.
func dnsChangeDevice(cfg *model.Configuration, id string, change func(*model.Device)) {
	d := (*cfg.Devices)[id]
	change(&d)
	(*cfg.Devices)[id] = d
}

func dnsPlanOf(cfg *model.Configuration, obs Observed, observed map[string]string) DNSPlan {
	return DNSNames(cfg, ResolveIdentity(cfg, obs, nil), observed)
}

// dnsAnswer is what the plan answers for a name: its addresses, or "NXDOMAIN", "NODATA" or "outside".
func dnsAnswer(p DNSPlan, name string) string {
	zone, addrs, found := p.Lookup(name)
	switch {
	case zone == nil:
		return "outside"
	case !found:
		return "NXDOMAIN"
	case len(addrs) == 0:
		return "NODATA"
	}
	s := make([]string, len(addrs))
	for i, a := range addrs {
		s[i] = a.String()
	}
	return strings.Join(s, ",")
}

func neighbor(addr, mac string, seen time.Time) Neighbor {
	return Neighbor{IP: ip(addr), MAC: mac, Seen: seen}
}

func TestADeviceNameDerivesToOneLowerCaseLabel(t *testing.T) {
	for _, tt := range []struct{ name, want string }{
		{"Kamera Flur 1", "kamera-flur-1"}, // not a valid Name today (no spaces), the derivation handles it
		{"Kamera_Flur_1", "kamera-flur-1"},
		{"Kamera_Flur.1", "kamera-flur-1"},
		{"ESP32-42", "esp32-42"},
		{"a--b", "a-b"},
		{"x_", "x"},
		{"_x", "x"},
		{"a.b", "a-b"},
		{"a_b", "a-b"},
		{"Müller", "m-ller"},
		{"-", ""},
		{"_.", ""},
		{"Ä", ""},
		{"", ""},
		{strings.Repeat("a", 63), strings.Repeat("a", 63)},
		{strings.Repeat("A", 64), strings.Repeat("a", 63)},
		// the cut at 63 characters ends in `-`, which goes too
		{strings.Repeat("a", 62) + "_b", strings.Repeat("a", 62)},
	} {
		if got := DNSLabel(tt.name); got != tt.want {
			t.Errorf("DNSLabel(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestANameThatDerivesToNothingHasNoDNSNameAndWarns(t *testing.T) {
	// the Name schema keeps such a name out today; a configuration built in Go shows what a later change would do
	cfg := dnsStored(t)
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.Name = "_" })
	p := dnsPlanOf(cfg, Observed{}, nil)
	if got := p.Devices[idESP]; got.Status != DNSNoLabel || got.Label != "" || got.FQDN != "" || !got.Derived {
		t.Fatalf("device = %+v, want status no_label without a label", got)
	}
	ws := warningsWith(Warnings(cfg), CodeDNSNameUnderivable)
	if len(ws) != 1 || ws[0].Path != esp+"/name" || !strings.Contains(ws[0].Message, "set a dns_name") {
		t.Fatalf("want one %s at %s/name, got %+v", CodeDNSNameUnderivable, esp, ws)
	}
	if errs := Validate(cfg); hasCode(errs, CodeDuplicateDNSName) || hasCode(errs, CodeReservedName) {
		t.Errorf("a device without a label has no name to check: %v", errs)
	}

	// a dns_name gives it one
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.DnsName = ptrTo("sensor") })
	if got := dnsPlanOf(cfg, Observed{}, nil).Devices[idESP]; got.Status != DNSResolves || got.FQDN != "sensor.lab.internal" {
		t.Errorf("with a dns_name: %+v", got)
	}
	if ws := warningsWith(Warnings(cfg), CodeDNSNameUnderivable); len(ws) != 0 {
		t.Errorf("a device with a dns_name needs no label from its name: %+v", ws)
	}

	// without any domain there is nothing to warn about
	cfg = stored(t)
	dnsSetDomain(t, cfg, idIoT, "")
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.Name = "_" })
	if ws := warningsWith(Warnings(cfg), CodeDNSNameUnderivable); len(ws) != 0 {
		t.Errorf("no domain, no warning: %+v", ws)
	}
}

func TestTheDNSNameOverridesTheDerivedLabel(t *testing.T) {
	cfg := dnsStored(t)
	p := dnsPlanOf(cfg, Observed{}, nil)
	if got := p.Devices[idESP]; got.Label != "esp32-42" || !got.Derived || got.FQDN != "esp32-42.lab.internal" {
		t.Fatalf("derived: %+v", got)
	}
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.DnsName = ptrTo("sensor") })
	p = dnsPlanOf(cfg, Observed{}, nil)
	if got := p.Devices[idESP]; got.Label != "sensor" || got.Derived || got.FQDN != "sensor.lab.internal" || got.Status != DNSResolves {
		t.Fatalf("explicit: %+v", got)
	}
	if got := dnsAnswer(p, "sensor.lab.internal"); got != "10.10.0.42" {
		t.Errorf("sensor.lab.internal = %s", got)
	}
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("the derived name is gone: %s", got)
	}
}

func TestADeviceIsNamedInTheDomainOfItsConfiguredNetworkElseWhereItIsObserved(t *testing.T) {
	cfg := dnsStored(t)
	dnsSetDomain(t, cfg, idHub, "vpn.internal")

	// esp32-42 has the network IoT: an observation elsewhere does not move its name
	p := dnsPlanOf(cfg, Observed{}, map[string]string{idESP: idHub})
	if got := p.Devices[idESP]; got.Network != idIoT || got.FQDN != "esp32-42.lab.internal" {
		t.Errorf("configured network: %+v", got)
	}

	// lab-host has no network: it is named where it is observed (10.50.0.10 is a client network of the hub)
	p = dnsPlanOf(cfg, Observed{}, map[string]string{idLab: idHub})
	got := p.Devices[idLab]
	if got.Network != idHub || got.FQDN != "lab-host.vpn.internal" || got.Status != DNSResolves || got.Address != ip("10.50.0.10") {
		t.Errorf("observed network: %+v", got)
	}
	if a := dnsAnswer(p, "lab-host.vpn.internal"); a != "10.50.0.10" {
		t.Errorf("lab-host.vpn.internal = %s", a)
	}

	// not observed anywhere: no domain
	p = dnsPlanOf(cfg, Observed{}, nil)
	if got := p.Devices[idLab]; got.Network != "" || got.Status != DNSNoDomain || got.FQDN != "" || got.Label != "lab-host" {
		t.Errorf("not observed: %+v", got)
	}

	// a network without a domain names nobody
	dnsSetDomain(t, cfg, idIoT, "")
	if got := dnsPlanOf(cfg, Observed{}, nil).Devices[idESP]; got.Status != DNSNoDomain || got.Network != idIoT || got.FQDN != "" {
		t.Errorf("no domain: %+v", got)
	}
}

func TestTheNameResolvesToTheFixedIPElseTheCurrentAddress(t *testing.T) {
	cfg := dnsStored(t) // esp32-42 has the reservation 10.10.0.42
	obs := Observed{Leases: []model.DhcpLease{lease("10.10.0.50", espMAC, time.Hour)}}
	p := dnsPlanOf(cfg, obs, nil)
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "10.10.0.42" {
		t.Errorf("with fixed_ip: %s, want the reservation", got)
	}
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.FixedIp = nil })
	p = dnsPlanOf(cfg, obs, nil)
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "10.10.0.50" {
		t.Errorf("without fixed_ip: %s, want the lease", got)
	}
	if got := p.Devices[idESP]; got.Status != DNSResolves || got.Address != ip("10.10.0.50") {
		t.Errorf("device = %+v", got)
	}
}

func TestAFixedIPThatAnotherDeviceHoldsIsNotTheAnswer(t *testing.T) {
	cfg := dnsStored(t)
	dnsPutDevice(cfg, idCam, "cam", camMAC, idIoT)
	// cam holds esp32-42's reserved address by a lease, which beats the reservation
	p := dnsPlanOf(cfg, Observed{
		Leases:    []model.DhcpLease{lease("10.10.0.42", camMAC, time.Hour)},
		Neighbors: []Neighbor{neighbor("10.10.0.60", espMAC, t0)},
	}, nil)
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "10.10.0.60" {
		t.Errorf("esp32-42.lab.internal = %s, want its observed address, not the reservation cam holds", got)
	}
	if got := dnsAnswer(p, "cam.lab.internal"); got != "10.10.0.42" {
		t.Errorf("cam.lab.internal = %s", got)
	}

	// without another address the name has none
	p = dnsPlanOf(cfg, Observed{Leases: []model.DhcpLease{lease("10.10.0.42", camMAC, time.Hour)}}, nil)
	if got := p.Devices[idESP]; got.Status != DNSNoAddress {
		t.Errorf("device = %+v, want no_address", got)
	}
}

func TestADeviceWithoutAnAddressHasNoRecord(t *testing.T) {
	cfg := dnsStored(t)
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.FixedIp = nil })
	p := dnsPlanOf(cfg, Observed{}, nil)
	if got := p.Devices[idESP]; got.Status != DNSNoAddress || got.FQDN != "esp32-42.lab.internal" || got.Address.IsValid() {
		t.Fatalf("device = %+v, want no_address", got)
	}
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("esp32-42.lab.internal = %s", got)
	}
	for _, r := range p.Reverse {
		if r.Name == "esp32-42.lab.internal" {
			t.Errorf("a device without an address has no PTR: %+v", r)
		}
	}
}

func TestTheAnswerIsTheDevicesAddressInsideTheDomainsNetwork(t *testing.T) {
	cfg := dnsStored(t)
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.FixedIp = nil })
	// the device's most current address (seen last) lies in another network
	obs := Observed{Neighbors: []Neighbor{
		neighbor("10.10.0.60", espMAC, t0),
		neighbor("10.20.0.5", espMAC, t0.Add(time.Minute)),
	}}
	id := ResolveIdentity(cfg, obs, nil)
	if cur := id.Current[idESP]; len(cur) != 2 || cur[0] != ip("10.20.0.5") {
		t.Fatalf("the test needs the outside address first: %v", cur)
	}
	p := DNSNames(cfg, id, nil)
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "10.10.0.60" {
		t.Errorf("esp32-42.lab.internal = %s, want the address inside IoT", got)
	}
	want := []DNSReverse{{ip("10.10.0.1"), "gw.lab.internal"}, {ip("10.10.0.60"), "esp32-42.lab.internal"}}
	if !reflect.DeepEqual(p.Reverse, want) {
		t.Errorf("reverse = %+v, want %+v", p.Reverse, want)
	}

	// seen only outside: no record
	p = dnsPlanOf(cfg, Observed{Neighbors: []Neighbor{neighbor("10.20.0.5", espMAC, t0)}}, nil)
	if got := p.Devices[idESP]; got.Status != DNSOutsideNetwork || got.Address.IsValid() {
		t.Errorf("device = %+v, want outside_network", got)
	}
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("esp32-42.lab.internal = %s", got)
	}

	// a WireGuard network's range includes the client networks of its clients (lab-host at 10.50.0.10)
	dnsSetDomain(t, cfg, idHub, "vpn.internal")
	if got := dnsPlanOf(cfg, Observed{}, map[string]string{idLab: idHub}).Devices[idLab]; got.Address != ip("10.50.0.10") || got.Status != DNSResolves {
		t.Errorf("lab-host = %+v, want 10.50.0.10 in the hub's client network", got)
	}
	// and lab-host seen in IoT has no address inside it
	if got := dnsPlanOf(cfg, Observed{}, map[string]string{idLab: idIoT}).Devices[idLab]; got.Status != DNSOutsideNetwork {
		t.Errorf("lab-host in IoT = %+v, want outside_network", got)
	}
}

func TestTheNameKeepsItsAddressWhileTwoAddressesStayConfirmed(t *testing.T) {
	cfg := dnsStored(t)
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.FixedIp = nil })
	a := neighbor("10.10.0.60", espMAC, t0)
	b := neighbor("10.10.0.61", espMAC, t0.Add(time.Minute))
	var prev *Identity
	var first DNSPlan
	// the readings come in any order and again and again; Seen is when the entry was first seen, so the
	// answer stays with the entry seen later
	for i, ns := range [][]Neighbor{{a, b}, {b, a}, {a, b}, {b, a}, {a, b}} {
		id := ResolveIdentity(cfg, Observed{Neighbors: ns}, prev)
		prev = &id
		p := DNSNames(cfg, id, nil)
		if i == 0 {
			first = p
			if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "10.10.0.61" {
				t.Fatalf("esp32-42.lab.internal = %s, want the entry seen later", got)
			}
			continue
		}
		if !reflect.DeepEqual(p, first) {
			t.Fatalf("reading %d changed the plan:\n%+v\nwant\n%+v", i, p, first)
		}
	}
}

func TestALeaseOutranksANeighborAddressForTheName(t *testing.T) {
	cfg := dnsStored(t)
	dnsChangeDevice(cfg, idESP, func(d *model.Device) { d.FixedIp = nil })
	// the device holds a lease but talks from an address it set by hand, seen later
	p := dnsPlanOf(cfg, Observed{
		Leases:    []model.DhcpLease{lease("10.10.0.50", espMAC, time.Hour)},
		Neighbors: []Neighbor{neighbor("10.10.0.50", espMAC, t0), neighbor("10.10.0.61", espMAC, t0.Add(time.Hour))},
	}, nil)
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "10.10.0.50" {
		t.Errorf("esp32-42.lab.internal = %s, want the lease address", got)
	}
}

func TestAWireGuardClientIsNamedInItsHubsDomain(t *testing.T) {
	cfg := dnsStored(t)
	p := dnsPlanOf(cfg, Observed{}, nil)
	if got := p.Devices[idClient]; got.Status != DNSNoDomain || got.Network != idHub || got.Label != "lab-ra" || !got.Derived {
		t.Errorf("a hub without a domain: %+v", got)
	}
	dnsSetDomain(t, cfg, idHub, "vpn.internal")
	p = dnsPlanOf(cfg, Observed{}, nil)
	if got := p.Devices[idClient]; got.Status != DNSResolves || got.FQDN != "lab-ra.vpn.internal" || got.Address != ip("10.99.0.2") {
		t.Errorf("client = %+v", got)
	}
	if got := dnsAnswer(p, "lab-ra.vpn.internal"); got != "10.99.0.2" {
		t.Errorf("lab-ra.vpn.internal = %s", got)
	}
	if got := dnsAnswer(p, "gw.vpn.internal"); got != "10.99.0.1" {
		t.Errorf("gw.vpn.internal = %s", got)
	}
}

func TestProbesAndDiscoveredDevicesHaveNoName(t *testing.T) {
	cfg := dnsStored(t)
	disc := "d0000000-0000-4000-8000-000000000001"
	p := dnsPlanOf(cfg, Observed{
		Probes:     map[string]ProbeObservation{idProbe: {MAC: "02:00:00:00:00:99", IPs: []netip.Addr{ip("10.10.0.200")}}},
		Discovered: []DiscoveredDevice{{ID: disc, MACs: []string{"02:00:00:00:00:98"}, IPs: []netip.Addr{ip("10.10.0.201")}, Network: idIoT}},
	}, map[string]string{idProbe: idIoT, disc: idIoT})
	for _, id := range []string{idProbe, disc} {
		if got, ok := p.Devices[id]; ok {
			t.Errorf("%s has a DNS name: %+v", id, got)
		}
	}
	if got := dnsAnswer(p, "probe-iot.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("probe-iot.lab.internal = %s", got)
	}
	for _, r := range p.Reverse {
		if r.Address == ip("10.10.0.200") || r.Address == ip("10.10.0.201") {
			t.Errorf("PTR for a probe or a discovered device: %+v", r)
		}
	}
}

func TestTheGatewayIsGwInEveryZone(t *testing.T) {
	cfg := dnsStored(t)
	dnsSetDomain(t, cfg, idHub, "vpn.internal")
	dnsSetDomain(t, cfg, idLink, "site-b.internal")
	p := dnsPlanOf(cfg, Observed{}, nil)
	for name, want := range map[string]string{
		"gw.lab.internal": "10.10.0.1", "gw.vpn.internal": "10.99.0.1", "gw.site-b.internal": "10.255.0.0", "GW.Lab.Internal.": "10.10.0.1",
	} {
		if got := dnsAnswer(p, name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	for _, z := range p.Zones {
		if gw := z.Gateway.String(); (z.Domain == "lab.internal" && gw != "10.10.0.1") || (z.Domain == "vpn.internal" && gw != "10.99.0.1") {
			t.Errorf("zone %s: gateway %s", z.Domain, gw)
		}
	}
	// a device named gw loses to the gateway
	dnsPutDevice(cfg, idCam, "gw", camMAC, "", func(d *model.Device) { d.Identifiers.Ipv4 = &[]string{"10.10.0.70"} })
	p = dnsPlanOf(cfg, Observed{}, map[string]string{idCam: idIoT})
	if got := p.Devices[idCam]; got.Status != DNSTaken || got.TakenBy != "" {
		t.Errorf("device gw = %+v, want taken by the gateway", got)
	}
	if got := dnsAnswer(p, "gw.lab.internal"); got != "10.10.0.1" {
		t.Errorf("gw.lab.internal = %s", got)
	}
}

func TestAStaticEntryUnderADomainIsAZoneRecordAndWinsOverTheDevice(t *testing.T) {
	cfg := dnsStored(t)
	dnsAddStatic(t, cfg, idIoT, "ESP32-42.Lab.Internal", "10.10.0.77")
	dnsAddStatic(t, cfg, idIoT, "lab.internal", "10.10.0.5")
	dnsAddStatic(t, cfg, idIoT, "printer.corp.example", "10.10.0.9")
	dnsAddStatic(t, cfg, idIoT, "a.b.lab.internal", "10.10.0.8")
	dnsAddStatic(t, cfg, idIoT, "*.wild.lab.internal", "10.10.0.6")
	// a static entry of another network under the domain is a record of the zone too
	dnsAddStatic(t, cfg, idHub, "nas.lab.internal", "10.10.0.10")
	p := dnsPlanOf(cfg, Observed{}, nil)

	if got := p.Devices[idESP]; got.Status != DNSShadowed {
		t.Errorf("device = %+v, want shadowed", got)
	}
	for name, want := range map[string]string{
		"esp32-42.lab.internal":   "10.10.0.77", // the static entry, not the device's 10.10.0.42
		"lab.internal":            "10.10.0.5",  // the apex
		"nas.lab.internal":        "10.10.0.10",
		"a.b.lab.internal":        "10.10.0.8",
		"b.lab.internal":          "NODATA", // an empty non-terminal
		"x.wild.lab.internal":     "NXDOMAIN",
		"printer.corp.example":    "outside", // outside every zone: not a record
		"unknown.lab.internal":    "NXDOMAIN",
		"ESP32-42.LAB.INTERNAL.":  "10.10.0.77",
		"something.else.internal": "outside",
	} {
		if got := dnsAnswer(p, name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	for _, r := range p.Zones[0].Records {
		if r.Name != strings.ToLower(r.Name) {
			t.Errorf("record %q is not lower case", r.Name)
		}
	}
	for _, r := range p.Reverse {
		if r.Address == ip("10.10.0.77") || r.Address == ip("10.10.0.10") || r.Address == ip("10.10.0.5") {
			t.Errorf("a static entry has no PTR: %+v", r)
		}
	}

	// without a domain the apex rule does not apply: the plan has no zone
	dnsSetDomain(t, cfg, idIoT, "")
	if p := dnsPlanOf(cfg, Observed{}, nil); len(p.Zones) != 0 || dnsAnswer(p, "lab.internal") != "outside" {
		t.Errorf("no domain, no zone: %+v", p.Zones)
	}
}

func TestAnObservedDeviceThatCollidesLosesToAConfiguredOneThenByID(t *testing.T) {
	cfg := dnsStored(t)
	// cam is named esp32_42 (label esp32-42) and has no network; esp32-42 has the network IoT
	dnsPutDevice(cfg, idCam, "esp32_42", camMAC, "")
	// two observed devices with the same label: printer and Printer_ (the lower UUID wins)
	dnsPutDevice(cfg, idCam2, "printer", cam2MAC, "")
	dnsPutDevice(cfg, idCam3, "Printer_", "02:00:00:00:00:13", "")
	observed := map[string]string{idCam: idIoT, idCam2: idIoT, idCam3: idIoT}
	p := dnsPlanOf(cfg, Observed{Neighbors: []Neighbor{
		neighbor("10.10.0.71", camMAC, t0), neighbor("10.10.0.72", cam2MAC, t0), neighbor("10.10.0.73", "02:00:00:00:00:13", t0),
	}}, observed)

	if got := p.Devices[idCam]; got.Status != DNSTaken || got.TakenBy != idESP {
		t.Errorf("cam = %+v, want taken by esp32-42", got)
	}
	if got := p.Devices[idCam2]; got.Status != DNSResolves || got.FQDN != "printer.lab.internal" {
		t.Errorf("printer = %+v", got)
	}
	if got := p.Devices[idCam3]; got.Status != DNSTaken || got.TakenBy != idCam2 {
		t.Errorf("Printer_ = %+v, want taken by printer", got)
	}
	if got := dnsAnswer(p, "esp32-42.lab.internal"); got != "10.10.0.42" {
		t.Errorf("esp32-42.lab.internal = %s", got)
	}
	if got := dnsAnswer(p, "printer.lab.internal"); got != "10.10.0.72" {
		t.Errorf("printer.lab.internal = %s", got)
	}
}

func TestThePreviewWarnsAboutAnObservedDeviceWhoseNameIsTaken(t *testing.T) {
	cfg := dnsStored(t)
	dnsPutDevice(cfg, idCam, "esp32_42", camMAC, "")
	dnsPutDevice(cfg, idCam2, "other", cam2MAC, "", func(d *model.Device) { d.DnsName = ptrTo("esp32-42") })
	obs := Observed{Neighbors: []Neighbor{neighbor("10.10.0.71", camMAC, t0), neighbor("10.10.0.72", cam2MAC, t0)}}
	observed := map[string]string{idCam: idIoT, idCam2: idIoT}
	ws := DNSNameWarnings(cfg, ResolveIdentity(cfg, obs, nil), observed)
	want := []string{"/devices/" + idCam + "/name", "/devices/" + idCam2 + "/dns_name"}
	if len(ws) != 2 || ws[0].Path != want[0] || ws[1].Path != want[1] {
		t.Fatalf("warnings = %+v, want %s at %v", ws, CodeDNSNameTaken, want)
	}
	for _, w := range ws {
		if w.Code != CodeDNSNameTaken || !strings.Contains(w.Message, "esp32-42.lab.internal") || !strings.Contains(w.Message, `device "esp32-42"`) {
			t.Errorf("warning %+v", w)
		}
	}
	// a device with a network is checked by the validation, not warned about; one seen nowhere has no name
	if ws := DNSNameWarnings(cfg, ResolveIdentity(cfg, obs, nil), nil); len(ws) != 0 {
		t.Errorf("not observed: %+v", ws)
	}
	// the gateway's gw
	dnsChangeDevice(cfg, idCam2, func(d *model.Device) { d.DnsName = ptrTo("gw") })
	ws = DNSNameWarnings(cfg, ResolveIdentity(cfg, obs, nil), observed)
	if len(ws) != 2 || !strings.Contains(ws[1].Message, "gateway's own name") {
		t.Errorf("gw: %+v", ws)
	}
}

func TestTheReverseEntriesNameEachAddressOnce(t *testing.T) {
	cfg := dnsStored(t)
	dnsSetDomain(t, cfg, idHub, "vpn.internal")
	// cam has the gateway's address as an explicit identifier: gw keeps the PTR
	dnsPutDevice(cfg, idCam, "cam", "", idIoT, func(d *model.Device) { d.Identifiers = &model.DeviceIdentifiers{Ipv4: &[]string{"10.10.0.1"}} })
	dnsAddStatic(t, cfg, idIoT, "broker.lab.internal", "10.10.0.42")
	p := dnsPlanOf(cfg, Observed{}, nil)
	if got := dnsAnswer(p, "cam.lab.internal"); got != "10.10.0.1" {
		t.Fatalf("cam.lab.internal = %s", got)
	}
	want := []DNSReverse{
		{ip("10.10.0.1"), "gw.lab.internal"},
		{ip("10.10.0.42"), "esp32-42.lab.internal"}, // not the static entry broker.lab.internal
		{ip("10.99.0.1"), "gw.vpn.internal"},
		{ip("10.99.0.2"), "lab-ra.vpn.internal"},
	}
	if !reflect.DeepEqual(p.Reverse, want) {
		t.Errorf("reverse = %+v\nwant %+v", p.Reverse, want)
	}
}

func TestThePlanIsSortedAndTheSameForTheSameInput(t *testing.T) {
	cfg := dnsStored(t)
	dnsSetDomain(t, cfg, idHub, "a-vpn.internal")
	dnsSetDomain(t, cfg, idLink, "z.test")
	dnsAddStatic(t, cfg, idIoT, "zz.lab.internal", "10.10.0.90")
	dnsAddStatic(t, cfg, idIoT, "aa.lab.internal", "10.10.0.91")
	dnsPutDevice(cfg, idCam, "mm", camMAC, idIoT)
	dnsPutDevice(cfg, idCam2, "bb", cam2MAC, idIoT)
	obs := Observed{Neighbors: []Neighbor{neighbor("10.10.0.80", camMAC, t0), neighbor("10.10.0.20", cam2MAC, t0)}}
	p := dnsPlanOf(cfg, obs, map[string]string{idLab: idHub})
	if !reflect.DeepEqual(p, dnsPlanOf(cfg, obs, map[string]string{idLab: idHub})) {
		t.Fatal("the same input gave another plan")
	}
	if !sort.SliceIsSorted(p.Zones, func(i, j int) bool { return p.Zones[i].Domain < p.Zones[j].Domain }) || len(p.Zones) != 3 {
		t.Errorf("zones not sorted: %+v", p.Zones)
	}
	for _, z := range p.Zones {
		if !sort.SliceIsSorted(z.Records, func(i, j int) bool { return z.Records[i].Name < z.Records[j].Name }) {
			t.Errorf("records of %s not sorted: %+v", z.Domain, z.Records)
		}
	}
	if !sort.SliceIsSorted(p.Reverse, func(i, j int) bool { return p.Reverse[i].Address.Less(p.Reverse[j].Address) }) {
		t.Errorf("reverse not sorted: %+v", p.Reverse)
	}
	var names []string
	for _, r := range p.Zones[1].Records {
		names = append(names, r.Name)
	}
	want := []string{"aa.lab.internal", "bb.lab.internal", "esp32-42.lab.internal", "gw.lab.internal", "mm.lab.internal", "zz.lab.internal"}
	if p.Zones[1].Domain != "lab.internal" || !reflect.DeepEqual(names, want) {
		t.Errorf("zone %s records = %v, want %v", p.Zones[1].Domain, names, want)
	}
}

func TestTheDomainHelpersFollowTheRules(t *testing.T) {
	for d, want := range map[string]bool{"internal": true, "x.internal": true, "x.test": true, "home.arpa": true, "a.home.arpa": true,
		"lab.testbed": false, "lab": false, "xinternal": false, "example.com": false} {
		if got := PrivateDomain(d); got != want {
			t.Errorf("PrivateDomain(%q) = %v", d, got)
		}
	}
	for d, want := range map[string]bool{"lab": true, "com": true, "internal": false, "test": false, "x.lab": false} {
		if got := TopLevelDomain(d); got != want {
			t.Errorf("TopLevelDomain(%q) = %v", d, got)
		}
	}
	for _, c := range []struct {
		name, domain string
		want         bool
	}{{"a.lab.internal", "lab.internal", true}, {"lab.internal", "lab.internal", true}, {"xlab.internal", "lab.internal", false}} {
		if got := InDomain(c.name, c.domain); got != c.want {
			t.Errorf("InDomain(%q, %q) = %v", c.name, c.domain, got)
		}
	}
}

// warningsWith returns the warnings with one code.
func warningsWith(ws []Warning, code string) []Warning {
	var out []Warning
	for _, w := range ws {
		if w.Code == code {
			out = append(out, w)
		}
	}
	return out
}

func hasCode(errs []model.ValidationError, code string) bool {
	for _, e := range errs {
		if e.Code == code {
			return true
		}
	}
	return false
}

// idOffice is a second local network, Office (10.20.0.0/24, office.internal), that dnsAddOffice adds.
const idOffice = "d0000000-0000-4000-8000-000000000001"

// dnsAddOffice adds the local network Office with the domain office.internal, a copy of IoT in 10.20.0.0/24.
func dnsAddOffice(t *testing.T, cfg *model.Configuration) {
	t.Helper()
	n := (*cfg.Networks)[idIoT]
	lan, err := n.AsLanNetwork()
	if err != nil {
		t.Fatal(err)
	}
	dom := "office.internal"
	lan.Name, lan.Address, lan.Dhcp, lan.Dns, lan.Routes = "Office", "10.20.0.1/24", nil, &model.NetworkDns{Domain: &dom}, nil
	var office model.Network
	if err := office.FromLanNetwork(lan); err != nil {
		t.Fatal(err)
	}
	(*cfg.Networks)[idOffice] = office
}

// A device behind a router of the network (a downstream route, plan §2.3) belongs to the network everywhere else
// (rules, faults, NetworkOf), so it is named in the network's domain too: configured with the network and identified
// by its address behind the router, and without a network, placed there by its address.
func TestADeviceBehindARouterOfTheNetworkIsNamedInItsDomain(t *testing.T) {
	cfg := dnsStored(t)
	withIoTRouter(t, cfg) // 10.30.0.0/24 via 10.10.0.2
	dnsPutDevice(cfg, idCam, "plc", "", idIoT, func(d *model.Device) { d.Identifiers = &model.DeviceIdentifiers{Ipv4: &[]string{"10.30.0.5"}} })
	dnsPutDevice(cfg, idCam2, "hmi", "", "", func(d *model.Device) { d.Identifiers = &model.DeviceIdentifiers{Ipv4: &[]string{"10.30.0.6"}} })
	id := ResolveIdentity(cfg, Observed{}, nil)
	placed := DNSPlacement(cfg, id)
	if placed[idCam2] != idIoT {
		t.Fatalf("hmi is placed in %q, want IoT (its address lies behind IoT's router)", placed[idCam2])
	}
	p := DNSNames(cfg, id, placed)
	for name, want := range map[string]string{"plc.lab.internal": "10.30.0.5", "hmi.lab.internal": "10.30.0.6"} {
		if got := dnsAnswer(p, name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if got := p.Devices[idCam]; got.Status != DNSResolves || got.Address != ip("10.30.0.5") {
		t.Errorf("plc = %+v, want resolves at 10.30.0.5", got)
	}
	rev := map[netip.Addr]string{}
	for _, r := range p.Reverse {
		rev[r.Address] = r.Name
	}
	if rev[ip("10.30.0.5")] != "plc.lab.internal" || rev[ip("10.30.0.6")] != "hmi.lab.internal" {
		t.Errorf("reverse = %+v", p.Reverse)
	}

	// a link's routes are its network too
	dnsSetDomain(t, cfg, idLink, "site-b.internal")
	n := (*cfg.Networks)[idLink]
	wg, _ := n.AsWireGuardNetwork()
	wg.Routes = &[]string{"10.60.0.0/24"}
	_ = n.FromWireGuardNetwork(wg)
	(*cfg.Networks)[idLink] = n
	dnsPutDevice(cfg, idCam3, "remote-plc", "", idLink, func(d *model.Device) { d.Identifiers = &model.DeviceIdentifiers{Ipv4: &[]string{"10.60.0.7"}} })
	p = dnsPlanOf(cfg, Observed{}, nil)
	if got := dnsAnswer(p, "remote-plc.site-b.internal"); got != "10.60.0.7" {
		t.Errorf("remote-plc.site-b.internal = %s, want the address behind the link's route", got)
	}
}

// A configured device without a network is named in the network of its most current address (Identity.Current), not
// in the one an older address lies in: a device that moves on is named where it is now while the entry of its old
// address lingers, and a new lease in the other network outranks the old one that has not expired yet.
func TestADeviceWithoutANetworkIsPlacedByItsMostCurrentAddress(t *testing.T) {
	cfg := dnsStored(t)
	dnsAddOffice(t, cfg)
	dnsPutDevice(cfg, idCam, "cam", camMAC, "")

	old := neighbor("10.10.0.71", camMAC, t0)
	old.Stale = true
	obs := Observed{Neighbors: []Neighbor{old, neighbor("10.20.0.5", camMAC, t0.Add(time.Minute))}}
	id := ResolveIdentity(cfg, obs, nil)
	if got := DNSPlacement(cfg, id)[idCam]; got != idOffice {
		t.Errorf("after the move: placed in %q, want Office (Current = %v)", got, id.Current[idCam])
	}
	p := DNSNames(cfg, id, DNSPlacement(cfg, id))
	if got := dnsAnswer(p, "cam.office.internal"); got != "10.20.0.5" {
		t.Errorf("cam.office.internal = %s", got)
	}
	if got := dnsAnswer(p, "cam.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("cam.lab.internal = %s, want NXDOMAIN", got)
	}

	// DHCP: the old lease in IoT is still active (and comes last), the new one in Office runs longer
	office := model.DhcpLease{Ip: "10.20.0.150", Mac: camMAC, Network: mustUUID(idOffice), ExpiresAt: t0.Add(time.Hour)}
	obs = Observed{Leases: []model.DhcpLease{office, lease("10.10.0.150", camMAC, 10*time.Minute)}}
	id = ResolveIdentity(cfg, obs, nil)
	if got := DNSPlacement(cfg, id)[idCam]; got != idOffice {
		t.Errorf("with two leases: placed in %q, want Office (Current = %v)", got, id.Current[idCam])
	}

	// seen nowhere, or only outside every network: not placed; a device with a network is never in the map
	id = ResolveIdentity(cfg, Observed{Neighbors: []Neighbor{neighbor("192.0.2.9", camMAC, t0)}}, nil)
	if got, ok := DNSPlacement(cfg, id)[idCam]; ok {
		t.Errorf("outside every network: placed in %q", got)
	}
	if _, ok := DNSPlacement(cfg, id)[idESP]; ok {
		t.Error("esp32-42 has a network of its own and is placed by the configuration")
	}
}

// A static entry that has the name of a device placed by observation wins, as it does for a device with a network;
// the preview says so (static_entry_shadows_device at the entry), as Warnings does for a device whose network is
// configured.
func TestThePreviewWarnsWhenAStaticEntryShadowsAnObservedDevice(t *testing.T) {
	cfg := dnsStored(t)
	dnsPutDevice(cfg, idCam, "cam", camMAC, "")
	dnsAddStatic(t, cfg, idIoT, "cam.lab.internal", "10.10.0.99")
	obs := Observed{Neighbors: []Neighbor{neighbor("10.10.0.71", camMAC, t0)}}
	id := ResolveIdentity(cfg, obs, nil)
	if got := DNSNames(cfg, id, DNSPlacement(cfg, id)).Devices[idCam]; got.Status != DNSShadowed {
		t.Fatalf("cam = %+v, want shadowed", got)
	}
	for _, w := range Warnings(cfg) {
		if w.Code == CodeStaticEntryShadowsDevice {
			t.Errorf("Warnings cannot know where cam is seen: %+v", w)
		}
	}
	ws := DNSNameWarnings(cfg, id, DNSPlacement(cfg, id))
	if len(ws) != 1 || ws[0].Code != CodeStaticEntryShadowsDevice || ws[0].Path != "/networks/"+idIoT+"/dns/static_entries/1/name" ||
		!strings.Contains(ws[0].Message, "cam.lab.internal") || !strings.Contains(ws[0].Message, `device "cam"`) {
		t.Errorf("warnings = %+v, want static_entry_shadows_device at the entry", ws)
	}
	// not seen: nothing to warn about
	id = ResolveIdentity(cfg, Observed{}, nil)
	if ws := DNSNameWarnings(cfg, id, DNSPlacement(cfg, id)); len(ws) != 0 {
		t.Errorf("not seen: %+v", ws)
	}
}

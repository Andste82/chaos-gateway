package domain

import (
	"strings"
	"testing"
)

// The validation of the domains and the DNS names (issue #166).

const (
	iotDomain = "/networks/" + idIoT + "/dns/domain"
	hubDomain = "/networks/" + idHub + "/dns/domain"
)

// dnsDoc is the example document with the domain lab.internal on the network IoT.
func dnsDoc(t *testing.T) doc {
	t.Helper()
	d := baseDoc(t)
	d.set(t, "lab.internal", "networks", idIoT, "dns", "domain")
	return d
}

// setHubDNS gives the hub a DNS block.
func (d doc) setHubDNS(t *testing.T, block string) {
	t.Helper()
	d.set(t, obj(t, block), "networks", idHub, "dns")
}

// addDevice adds a configured device from a flow-style object.
func (d doc) addDevice(t *testing.T, id, device string) {
	t.Helper()
	d.set(t, obj(t, device), "devices", id)
}

func TestLocalAndNamesUnderItAreRefusedAsDomain(t *testing.T) {
	for _, dom := range []string{"local", "x.local", "localhost", "a.localhost", "invalid", "a.onion", "alt", "x.alt", "arpa",
		"in-addr.arpa", "10.in-addr.arpa", "10.10", "x.123", "1.2.3.4"} {
		t.Run(dom, func(t *testing.T) {
			d := baseDoc(t)
			d.set(t, dom, "networks", idIoT, "dns", "domain")
			errs := d.validate(t)
			wantError(t, errs, iotDomain, CodeReservedDomain)
			for _, e := range errs {
				if e.Code == CodeReservedDomain && !strings.Contains(e.Message, dom) {
					t.Errorf("the message does not name the domain: %s", e.Message)
				}
			}
			// a WireGuard network too
			d = baseDoc(t)
			d.setHubDNS(t, `{domain: "`+dom+`"}`)
			wantError(t, d.validate(t), hubDomain, CodeReservedDomain)
		})
	}
	for _, c := range []struct{ dom, says string }{
		{"x.local", "multicast DNS"}, {"in-addr.arpa", "home.arpa"}, {"10.10", "all digits"}, {"a.onion", "Tor"},
	} {
		d := baseDoc(t)
		d.set(t, c.dom, "networks", idIoT, "dns", "domain")
		for _, e := range d.validate(t) {
			if e.Code == CodeReservedDomain && !strings.Contains(e.Message, c.says) {
				t.Errorf("%s: the message %q does not say %q", c.dom, e.Message, c.says)
			}
		}
	}
	for _, dom := range []string{"home.arpa", "x.home.arpa", "x1.internal", "lab.internal", "internal", "a1.b2.test", "lan"} {
		d := baseDoc(t)
		d.set(t, dom, "networks", idIoT, "dns", "domain")
		if errs := d.validate(t); errs.Has(iotDomain, CodeReservedDomain) {
			t.Errorf("%s is allowed:\n%s", dom, dump(errs))
		}
	}
	// the schema keeps the domain in lower case without a trailing dot, and short enough for a label under it
	for _, dom := range []string{"Lab.internal", "lab.internal.", "-lab.internal", "", strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + ".internal"} {
		d := baseDoc(t)
		d.set(t, dom, "networks", idIoT, "dns", "domain")
		if errs := d.validate(t); len(errs) == 0 {
			t.Errorf("%q must be refused by the schema", dom)
		}
	}
}

func TestTheSameDomainOnTwoNetworksIsRefused(t *testing.T) {
	d := dnsDoc(t)
	d.setHubDNS(t, `{domain: lab.internal}`)
	errs := d.validate(t)
	// reported at the network with the higher UUID, naming the other
	wantError(t, errs, hubDomain, CodeDuplicateDomain)
	if errs.Has(iotDomain, CodeDuplicateDomain) {
		t.Errorf("the first network keeps its domain:\n%s", dump(errs))
	}
	for _, e := range errs {
		if e.Code == CodeDuplicateDomain && !strings.Contains(e.Message, `"IoT"`) {
			t.Errorf("the message does not name the other network: %s", e.Message)
		}
	}
	// a link too
	d = dnsDoc(t)
	d.set(t, obj(t, `{domain: lab.internal}`), "networks", idLink, "dns")
	wantError(t, d.validate(t), "/networks/"+idLink+"/dns/domain", CodeDuplicateDomain)
}

func TestADomainUnderAnotherNetworksDomainIsRefused(t *testing.T) {
	d := dnsDoc(t)
	d.setHubDNS(t, `{domain: vpn.lab.internal}`)
	errs := d.validate(t)
	wantError(t, errs, hubDomain, CodeNestedDomain)
	if errs.Has(iotDomain, CodeNestedDomain) {
		t.Errorf("only the subdomain is refused:\n%s", dump(errs))
	}
	// the other way round: the LAN's domain under the WireGuard network's
	d = baseDoc(t)
	d.set(t, "iot.vpn.internal", "networks", idIoT, "dns", "domain")
	d.setHubDNS(t, `{domain: vpn.internal}`)
	wantError(t, d.validate(t), iotDomain, CodeNestedDomain)
	// a name that only ends in the same letters is not under it
	d = dnsDoc(t)
	d.setHubDNS(t, `{domain: xlab.internal}`)
	wantValid(t, d.validate(t))
}

func TestTwoDevicesWithTheSameNameInADomainAreRefused(t *testing.T) {
	esp := "/devices/" + idESP
	newDev := "/devices/" + idNew
	t.Run("explicit and explicit", func(t *testing.T) {
		d := dnsDoc(t)
		d.set(t, "cam", "devices", idESP, "dns_name")
		d.addDevice(t, idNew, `{name: cam-two, network: IoT, dns_name: cam}`)
		errs := d.validate(t)
		wantError(t, errs, newDev+"/dns_name", CodeDuplicateDNSName)
		if errs.Has(esp+"/dns_name", CodeDuplicateDNSName) {
			t.Errorf("the first device keeps its name:\n%s", dump(errs))
		}
		for _, e := range errs {
			if e.Code == CodeDuplicateDNSName && (!strings.Contains(e.Message, "cam.lab.internal") || !strings.Contains(e.Message, `device "esp32-42"`)) {
				t.Errorf("message %q", e.Message)
			}
		}
	})
	t.Run("explicit and derived", func(t *testing.T) {
		d := dnsDoc(t)
		d.set(t, "cam", "devices", idESP, "dns_name")
		d.addDevice(t, idNew, `{name: Cam, network: IoT}`)
		wantError(t, d.validate(t), newDev+"/name", CodeDuplicateDNSName)
	})
	t.Run("a.b and a_b", func(t *testing.T) {
		d := dnsDoc(t)
		d.addDevice(t, idNew, `{name: a.b, network: IoT}`)
		d.addDevice(t, idNew2, `{name: a_b, network: IoT}`)
		wantError(t, d.validate(t), "/devices/"+idNew2+"/name", CodeDuplicateDNSName)
	})
	t.Run("a device and a WireGuard client", func(t *testing.T) {
		d := dnsDoc(t)
		d.setHubDNS(t, `{domain: vpn.internal}`)
		d.addDevice(t, idNew, `{name: lab_rA, network: lab-hub}`) // label lab-ra, as the client lab-rA
		wantError(t, d.validate(t), newDev+"/name", CodeDuplicateDNSName)
	})
	t.Run("two clients", func(t *testing.T) {
		d := dnsDoc(t)
		d.setHubDNS(t, `{domain: vpn.internal}`)
		d.set(t, obj(t, `{name: lab.rA, address: 10.99.0.3}`), "networks", idHub, "clients", idNew)
		wantError(t, d.validate(t), "/networks/"+idHub+"/clients/"+idNew+"/name", CodeDuplicateDNSName)
	})
	t.Run("the same label in two domains", func(t *testing.T) {
		d := dnsDoc(t)
		d.setHubDNS(t, `{domain: vpn.internal}`)
		d.addDevice(t, idNew, `{name: esp32_42, network: lab-hub}`)
		wantValid(t, d.validate(t))
	})
	t.Run("without a domain", func(t *testing.T) {
		d := baseDoc(t)
		d.del(t, "networks", idIoT, "dns", "domain")
		d.addDevice(t, idNew, `{name: esp32_42, network: IoT}`)
		d.addDevice(t, idNew2, `{name: lab_rA, network: lab-hub}`)
		wantValid(t, d.validate(t))
	})
	t.Run("a device without a network", func(t *testing.T) {
		d := dnsDoc(t)
		d.addDevice(t, idNew, `{name: esp32_42}`) // named where it is observed: the preview warns instead
		wantValid(t, d.validate(t))
	})
}

// A WireGuard client has no dns_name: its DNS name is always derived from its name. An error about a client's name tells
// the user to rename the client, or to give the configured device it collides with a dns_name, never to set a dns_name
// the client cannot have.
func TestAnErrorAboutTheNameOfAWireGuardClientDoesNotAskForADNSName(t *testing.T) {
	client := "/networks/" + idHub + "/clients/" + idClient + "/name"
	message := func(t *testing.T, errs ValidationErrors, path, code string) string {
		t.Helper()
		for _, e := range errs {
			if e.Path == path && e.Code == code {
				return e.Message
			}
		}
		t.Fatalf("want %s at %s, got:\n%s", code, path, dump(errs))
		return ""
	}
	t.Run("a client after another client", func(t *testing.T) {
		d := dnsDoc(t)
		d.setHubDNS(t, `{domain: vpn.internal}`)
		d.set(t, obj(t, `{name: lab.rA, address: 10.99.0.3}`), "networks", idHub, "clients", idNew)
		got := message(t, d.validate(t), "/networks/"+idHub+"/clients/"+idNew+"/name", CodeDuplicateDNSName)
		if want := `lab-ra.vpn.internal is already the DNS name of WireGuard client "lab-rA"; rename the WireGuard client ` +
			`(its DNS name is derived from its name)`; got != want {
			t.Errorf("message %q, want %q", got, want)
		}
	})
	t.Run("a client after a configured device", func(t *testing.T) {
		d := dnsDoc(t)
		d.setHubDNS(t, `{domain: vpn.internal}`)
		lower := "0aaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee" // before the client by UUID: the error goes to the client
		d.addDevice(t, lower, `{name: lab_rA, network: lab-hub}`)
		got := message(t, d.validate(t), client, CodeDuplicateDNSName)
		if want := `lab-ra.vpn.internal is already the DNS name of device "lab_rA"; rename the WireGuard client, or set a ` +
			`dns_name on device "lab_rA"`; got != want {
			t.Errorf("message %q, want %q", got, want)
		}
	})
	t.Run("a device after a client", func(t *testing.T) {
		d := dnsDoc(t)
		d.setHubDNS(t, `{domain: vpn.internal}`)
		d.addDevice(t, idNew, `{name: lab_rA, network: lab-hub}`)
		if got := message(t, d.validate(t), "/devices/"+idNew+"/name", CodeDuplicateDNSName); !strings.HasSuffix(got, "; set a dns_name") {
			t.Errorf("message %q", got)
		}
	})
	t.Run("a client named gw", func(t *testing.T) {
		d := dnsDoc(t)
		d.setHubDNS(t, `{domain: vpn.internal}`)
		d.set(t, "GW", "networks", idHub, "clients", idClient, "name")
		got := message(t, d.validate(t), client, CodeReservedName)
		if want := "gw.vpn.internal is the gateway's own name; rename the WireGuard client (its DNS name is derived from its name)"; got != want {
			t.Errorf("message %q, want %q", got, want)
		}
	})
}

func TestGwIsReservedInADomain(t *testing.T) {
	d := dnsDoc(t)
	d.addDevice(t, idNew, `{name: gateway-dev, network: IoT, dns_name: gw}`)
	d.addDevice(t, idNew2, `{name: GW, network: IoT}`)
	d.set(t, []any{obj(t, `{name: mock-broker.iot.test, addresses: [10.10.0.5]}`), obj(t, `{name: GW.lab.internal, addresses: [10.10.0.9]}`)},
		"networks", idIoT, "dns", "static_entries")
	errs := d.validate(t)
	wantError(t, errs, "/devices/"+idNew+"/dns_name", CodeReservedName)
	wantError(t, errs, "/devices/"+idNew2+"/name", CodeReservedName)
	wantError(t, errs, "/networks/"+idIoT+"/dns/static_entries/1/name", CodeReservedName)
	for _, e := range errs {
		if e.Code == CodeReservedName && !strings.Contains(e.Message, "gw.lab.internal") {
			t.Errorf("message %q", e.Message)
		}
	}
	// without a domain gw is a name like any other
	d = baseDoc(t)
	d.del(t, "networks", idIoT, "dns", "domain")
	d.addDevice(t, idNew, `{name: GW, network: IoT}`)
	wantValid(t, d.validate(t))
}

func TestTheSameZoneNameAsAStaticEntryOfTwoNetworksIsRefused(t *testing.T) {
	d := dnsDoc(t)
	d.set(t, []any{obj(t, `{name: nas.lab.internal, addresses: [10.10.0.5]}`), obj(t, `{name: printer.corp, addresses: [10.10.0.6]}`)},
		"networks", idIoT, "dns", "static_entries")
	d.setHubDNS(t, `{static_entries: [{name: NAS.lab.internal, addresses: [10.10.0.7]}, {name: printer.corp, addresses: [10.99.0.6]}]}`)
	errs := d.validate(t)
	wantError(t, errs, "/networks/"+idHub+"/dns/static_entries/0/name", CodeDuplicateName)
	// a name outside every zone keeps its per-network scope and may repeat
	if errs.Has("/networks/"+idHub+"/dns/static_entries/1/name", CodeDuplicateName) || len(errs) != 1 {
		t.Errorf("want only the zone name refused:\n%s", dump(errs))
	}
	if !strings.Contains(errs[0].Message, `"IoT"`) {
		t.Errorf("the message does not name the other network: %s", errs[0].Message)
	}
}

func TestTheStaticEntriesOfAWireGuardNetworkAreValidated(t *testing.T) {
	d := baseDoc(t)
	d.setHubDNS(t, `{domain: vpn.internal, static_entries: [{name: nas.vpn.internal, addresses: [10.99.0.9]}, {name: NAS.vpn.internal, addresses: [10.99.0.8]}]}`)
	wantError(t, d.validate(t), "/networks/"+idHub+"/dns/static_entries/1/name", CodeDuplicateName)

	d = baseDoc(t)
	d.setHubDNS(t, `{domain: vpn.internal, static_entries: [{name: gw.vpn.internal, addresses: [10.99.0.9]}]}`)
	wantError(t, d.validate(t), "/networks/"+idHub+"/dns/static_entries/0/name", CodeReservedName)

	// the schema of the block: a WireGuard network has no redirect_hardcoded or block_dot
	d = baseDoc(t)
	d.setHubDNS(t, `{redirect_hardcoded: true}`)
	if errs := d.validate(t); len(errs) == 0 {
		t.Error("redirect_hardcoded is not a field of a WireGuard network's DNS")
	}

	d = baseDoc(t)
	d.setHubDNS(t, `{domain: vpn.internal, static_entries: [{name: nas.vpn.internal, addresses: [10.99.0.9]}]}`)
	wantValid(t, d.validate(t))
}

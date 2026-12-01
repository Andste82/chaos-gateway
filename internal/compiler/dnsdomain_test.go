package compiler

import (
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// Option 15 and the network's DNS domain (issue #166, plan §2.7): the domain is the default of the search domain the
// DHCP server hands out.

// withDomain gives a local network the DNS domain.
func withDomain(cfg *model.Configuration, id, domain string) {
	n := (*cfg.Networks)[id]
	lan, _ := n.AsLanNetwork()
	if lan.Dns == nil {
		lan.Dns = &model.NetworkDns{}
	}
	lan.Dns.Domain = &domain
	_ = n.FromLanNetwork(lan)
	(*cfg.Networks)[id] = n
}

func iotSubnet(t *testing.T, tg *Target) string {
	t.Helper()
	if tg.HasErrors() || tg.Kea == nil {
		t.Fatalf("%+v", tg.Problems)
	}
	for _, s := range tg.Kea.Config.Subnets {
		if s.Network == iotNet {
			return s.Domain
		}
	}
	t.Fatal("no subnet of IoT")
	return ""
}

func TestOption15IsTheNetworkDomainUnlessSetExplicitly(t *testing.T) {
	tg := compileBasic(t, func(c *model.Configuration, _ *Host) {
		withDHCP(c, iotNet, &model.DhcpScope{})
		withDomain(c, iotNet, "lab.internal")
	})
	if got := iotSubnet(t, tg); got != "lab.internal" {
		t.Errorf("option 15 %q, want the network's domain", got)
	}
	if !strings.Contains(tg.Kea.Text, `"lab.internal"`) {
		t.Errorf("Kea's configuration has no domain-name: %s", tg.Kea.Text)
	}
	// options without a domain keep the default
	tg = compileBasic(t, func(c *model.Configuration, _ *Host) {
		withDHCP(c, iotNet, &model.DhcpScope{Options: &model.DhcpOptions{NtpServers: &[]string{"10.10.0.5"}}})
		withDomain(c, iotNet, "lab.internal")
	})
	if got := iotSubnet(t, tg); got != "lab.internal" {
		t.Errorf("option 15 %q with other options set, want the network's domain", got)
	}
	// an explicit one overrides it for the DHCP clients
	tg = compileBasic(t, func(c *model.Configuration, _ *Host) {
		withDHCP(c, iotNet, &model.DhcpScope{Options: &model.DhcpOptions{Domain: ptr("corp.example.com")}})
		withDomain(c, iotNet, "lab.internal")
	})
	if got := iotSubnet(t, tg); got != "corp.example.com" {
		t.Errorf("option 15 %q, want the explicit one", got)
	}
}

func TestAnEmptyOption15SendsNone(t *testing.T) {
	tg := compileBasic(t, func(c *model.Configuration, _ *Host) {
		withDHCP(c, iotNet, &model.DhcpScope{Options: &model.DhcpOptions{Domain: ptr("")}})
		withDomain(c, iotNet, "lab.internal")
	})
	if got := iotSubnet(t, tg); got != "" {
		t.Errorf("option 15 %q, want none", got)
	}
	if strings.Contains(tg.Kea.Text, `"domain-name"`) || strings.Contains(tg.Kea.Text, "lab.internal") {
		t.Errorf("Kea sends a domain: %s", tg.Kea.Text)
	}
}

func TestWithoutADomainThereIsNoOption15(t *testing.T) {
	tg := compileBasic(t, func(c *model.Configuration, _ *Host) {
		withDHCP(c, iotNet, &model.DhcpScope{})
		// another network's domain is not this one's
		withDHCP(c, labNet, &model.DhcpScope{})
		withDomain(c, labNet, "lab.internal")
	})
	if got := iotSubnet(t, tg); got != "" {
		t.Errorf("option 15 %q in a network without a domain", got)
	}
	for _, s := range tg.Kea.Config.Subnets {
		if s.Network == labNet && s.Domain != "lab.internal" {
			t.Errorf("Lab: option 15 %q", s.Domain)
		}
	}
}

// A set_options action starts from the network's options, the domain included: an action that does not touch the
// domain keeps the network's, one that names a domain replaces it while it lasts (the zone stays as it is).
func TestASetOptionsActionWithoutADomainKeepsTheNetworksDomain(t *testing.T) {
	w := dhcpWorld(t, false)
	lease := "10m"
	withDHCP(w.cfg, iotNet, &model.DhcpScope{LeaseTime: &lease})
	withDomain(w.cfg, iotNet, "lab.internal")
	w.dhcp(`{target: {network: IoT}, dhcp: {action: set_options, options: {router: 10.10.0.9}}}`, 0)
	s := subnetOf(compiled(t, w), iotNet)
	if s.Router.String() != "10.10.0.9" || s.Domain != "lab.internal" {
		t.Errorf("router %s, option 15 %q, want 10.10.0.9 and the network's domain", s.Router, s.Domain)
	}
	// a device's set_options starts from the network's options too
	w.dhcp(`{target: {device: esp32-42}, dhcp: {action: set_options, options: {router: 10.10.0.8}}}`, 0)
	if r, ok := reservationFor(subnetOf(compiled(t, w), iotNet), macESP42); !ok || r.Options.Domain != "lab.internal" {
		t.Errorf("the device's reservation: %+v", r)
	}
	w.dhcp(`{target: {network: IoT}, dhcp: {action: set_options, options: {domain: other.test}}}`, 0)
	if s := subnetOf(compiled(t, w), iotNet); s.Domain != "other.test" {
		t.Errorf("an action that names a domain: %q", s.Domain)
	}
}

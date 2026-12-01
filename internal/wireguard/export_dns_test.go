package wireguard

import (
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// The DNS line of a client's export and the hub's DNS domain (issue #166): a hub with a domain gives the clients that
// use the gateway's DNS the domain as their search domain.

// dnsLineOf exports the client of the example's hub with the hub's domain ("" for none) and the client's dns block, and
// returns the DNS line without "DNS = ", "" when there is none.
func dnsLineOf(t *testing.T, domain string, dns *model.WireGuardClientDns) string {
	t.Helper()
	in, hubID, cid, _, _ := exportSetup(t)
	n := (*in.Config.Networks)[hubID]
	wg, _ := n.AsWireGuardNetwork()
	wg.Dns = nil
	if domain != "" {
		wg.Dns = &model.WireGuardNetworkDns{Domain: &domain}
	}
	c := (*wg.Clients)[cid]
	c.Dns = dns
	(*wg.Clients)[cid] = c
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[hubID] = n
	e, err := ClientConfig(in, hubID, cid)
	if err != nil {
		t.Fatal(err)
	}
	lines := 0
	out := ""
	for _, l := range strings.Split(e.Conf, "\n") {
		if v, ok := strings.CutPrefix(l, "DNS = "); ok {
			out = v
			lines++
		}
	}
	if lines > 1 {
		t.Errorf("%d DNS lines:\n%s", lines, e.Conf)
	}
	return out
}

func dnsMode(m string) *model.WireGuardClientDns {
	mode := model.WireGuardClientDnsMode(m)
	return &model.WireGuardClientDns{Mode: &mode}
}

func TestTheGatewayModeCarriesTheHubsDomain(t *testing.T) {
	if got := dnsLineOf(t, "lab.internal", dnsMode("gateway")); got != "10.99.0.1, lab.internal" {
		t.Errorf("DNS = %q, want the hub's address and its domain", got)
	}
}

// The web UI writes no dns block for a client that uses the gateway's DNS, and the spec's default mode is gateway: such a
// client gets the domain as well.
func TestAClientAsTheUIWritesItExportsTheHubsDomain(t *testing.T) {
	for name, dns := range map[string]*model.WireGuardClientDns{"no dns block": nil, "a dns block without a mode": {}} {
		if got := dnsLineOf(t, "lab.internal", dns); got != "10.99.0.1, lab.internal" {
			t.Errorf("%s: DNS = %q, want the hub's address and its domain", name, got)
		}
	}
}

// Without a domain the export is what it was before #166: a client without a mode gets no DNS line (wg-quick needs
// resolvconf for one), the others the line of their mode.
func TestWithoutAHubDomainTheExportIsUnchanged(t *testing.T) {
	custom := dnsMode("custom")
	custom.Servers = &[]string{"9.9.9.9"}
	for name, c := range map[string]struct {
		dns  *model.WireGuardClientDns
		want string
	}{
		"no dns block":         {nil, ""},
		"a block without mode": {&model.WireGuardClientDns{}, ""},
		"gateway":              {dnsMode("gateway"), "10.99.0.1"},
		"custom":               {custom, "9.9.9.9"},
		"none":                 {dnsMode("none"), ""},
	} {
		if got := dnsLineOf(t, "", c.dns); got != c.want {
			t.Errorf("%s: DNS = %q, want %q", name, got, c.want)
		}
	}
}

func TestCustomAndNoneCarryNoDomain(t *testing.T) {
	custom := dnsMode("custom")
	custom.Servers = &[]string{"9.9.9.9", "1.1.1.1"}
	// custom servers cannot answer the gateway's domain
	if got := dnsLineOf(t, "lab.internal", custom); got != "9.9.9.9, 1.1.1.1" {
		t.Errorf("custom: DNS = %q", got)
	}
	if got := dnsLineOf(t, "lab.internal", dnsMode("none")); got != "" {
		t.Errorf("none: DNS = %q", got)
	}
}

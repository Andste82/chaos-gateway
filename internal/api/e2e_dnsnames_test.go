//go:build testbed

package api_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/testbed"
)

// The gateway's own DNS names on the real kernel (issue #166, plan §2.6): a network with the domain lab.internal and the
// configured device Kamera_Flur_1 (the MAC of client A), whose name the DNS proxy in the service namespace answers for
// clients of every network, with the address the gateway observes for the device now. The upstream is the dnsmasq of the
// fault bed, which logs every query it gets, so a test can show that a name of the zone never reached it.
//
// The issue names the device `Kamera Flur 1`; the Name schema refuses spaces, so the tests use `Kamera_Flur_1`, which
// derives to the same label (the derivation of the name with spaces is a level 0 test, see docs/open-items.md I166-02).

const (
	namesCamID   = "cccccccc-3333-4333-8333-cccccccccccc"
	namesCamName = "kamera-flur-1.lab.internal"
	namesLabID   = "5d3a8e6f-2b1c-4d7e-9f08-a1b2c3d4e5f6"
	namesRCID    = "6e7f8091-aabb-4c2d-8e3f-4a5b6c7d8e9f"
)

// namesBed is the fault bed with the device's name: the upstream logs its queries, the gateway observes the neighbor table every
// second as the product does, IoT has the domain lab.internal and the device Kamera_Flur_1, and A has talked to the gateway.
type namesBed struct {
	*faultBed
	upstreamLog string
}

// newNamesBed starts the bed; patch is merged into the revision that sets the domain and the device (more networks or clients).
func newNamesBed(t *testing.T, patch map[string]any) *namesBed {
	t.Helper()
	logFile := filepath.Join(t.TempDir(), "dnsmasq.log")
	b := &namesBed{faultBed: newFaultBed(t, "--log-queries", "--log-facility="+logFile), upstreamLog: logFile}
	if err := b.g.e.PollObserved(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{
		"networks": map[string]any{iotID: map[string]any{"dns": map[string]any{"domain": "lab.internal"}}},
		"devices": map[string]any{namesCamID: map[string]any{"name": "Kamera_Flur_1", "network": iotID,
			"identifiers": map[string]any{"macs": []any{testbed.ClientAMAC}}}},
	}
	for k, v := range patch {
		if m, ok := v.(map[string]any); ok {
			if have, ok := doc[k].(map[string]any); ok {
				for id, part := range m {
					have[id] = part
				}
				continue
			}
		}
		doc[k] = v
	}
	b.g.token = b.admin
	if r := b.g.apply(b.g.mustPatch(doc)); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	// the device talks: the gateway sees its neighbor entry, and its name resolves to its address
	if !pingOK(b.top.A, "", testbed.LAN0Gateway) {
		t.Fatal("A does not reach the gateway")
	}
	waitFor(t, 30*time.Second, namesCamName+" resolves to A's address", func() bool {
		return b.addrOf(namesCamName) == testbed.ClientAAddr
	})
	return b
}

// digFrom runs dig from a namespace against a server and returns the whole answer.
func digFrom(ns *testbed.Namespace, server, name string, extra ...string) (string, error) {
	args := append([]string{"+time=2", "+tries=1"}, extra...)
	args = append(args, "@"+server, name)
	return ns.Run(context.Background(), "dig", args...)
}

// shortFrom is digFrom +short with the answer trimmed ("" when the query failed).
func shortFrom(ns *testbed.Namespace, server, name string, extra ...string) string {
	out, err := digFrom(ns, server, name, append([]string{"+short"}, extra...)...)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// ptrFrom asks a server for the PTR of an address (dig -x) and returns the name ("" when the query failed).
func ptrFrom(ns *testbed.Namespace, server, addr string) string {
	out, err := ns.Run(context.Background(), "dig", "+short", "+time=2", "+tries=1", "@"+server, "-x", addr)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// digStatus is the status of dig's answer (NOERROR, NXDOMAIN, ...).
func digStatus(out string) string {
	if m := regexp.MustCompile(`status: (\w+)`).FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

// digAnswers is the number of the answer section's records ("ANSWER: n").
func digAnswers(out string) string {
	if m := regexp.MustCompile(`ANSWER: (\d+)`).FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

// The first acceptance of #166: a network with the domain lab.internal and an adopted device without dns_name; a client of another
// test network (C in Lab, asking its own gateway address), a client of the device's network through the search list of its resolver
// (B, the short name) and a client of a WireGuard network through its tunnel resolve kamera-flur-1.lab.internal to the device's address,
// and gw.lab.internal is the gateway's address in IoT.
func TestAClientResolvesADeviceNameOfAnyNetworkOnTheRealKernel(t *testing.T) {
	b := newNamesBed(t, map[string]any{"networks": map[string]any{
		namesLabID: map[string]any{"type": "lan", "name": "Lab", "address": testbed.LAN1Gateway + "/24",
			"interfaces": []any{map[string]any{"name": "lan1", "mac": testbed.GWLan1MAC}}},
		hubID: map[string]any{"clients": map[string]any{
			namesRCID: map[string]any{"name": "rC", "address": "10.99.0.4", "keepalive": "1s", "key": map[string]any{"mode": "generated"}},
		}}}})

	// C in the network Lab asks the gateway's address in its own network: the zone of IoT answers it too
	waitFor(t, 30*time.Second, "C resolves the name through its own gateway address", func() bool {
		return shortFrom(b.top.C, testbed.LAN1Gateway, namesCamName) == testbed.ClientAAddr
	})
	if got := b.addrOf("gw.lab.internal"); got != testbed.LAN0Gateway {
		t.Errorf("gw.lab.internal = %q, want %s", got, testbed.LAN0Gateway)
	}
	if got := shortFrom(b.top.C, testbed.LAN1Gateway, "gw.lab.internal"); got != testbed.LAN0Gateway {
		t.Errorf("gw.lab.internal from C = %q, want %s (the gateway's address in the zone's network)", got, testbed.LAN0Gateway)
	}

	// B uses the search domain, as a DHCP client that got option 15: `ip netns exec` mounts /etc/netns/<ns>/resolv.conf over the
	// namespace's /etc/resolv.conf, and dig +search tries the short name under the search list
	dir := filepath.Join("/etc/netns", b.top.B.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, "resolv.conf"), []byte("nameserver "+testbed.LAN0Gateway+"\nsearch lab.internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := b.top.B.Run(context.Background(), "dig", "+search", "+short", "+time=2", "+tries=1", "kamera-flur-1")
	if err != nil || strings.TrimSpace(out) != testbed.ClientAAddr {
		t.Errorf("the short name through the search list from B: %q %v", out, err)
	}

	// rC through its tunnel: the hub has no domain, so the export has no DNS line and wg-quick needs no resolvconf
	r := b.g.do("GET", "/networks/lab-hub/clients/rC/export", nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if strings.Contains(string(r.Body), "DNS =") {
		t.Fatalf("the export of a client of a hub without a domain has a DNS line:\n%s", r.Body)
	}
	conf := filepath.Join(t.TempDir(), "wgrc.conf")
	if err := os.WriteFile(conf, r.Body, 0o600); err != nil {
		t.Fatal(err)
	}
	b.top.RC.Must("wg-quick", "up", conf)
	waitFor(t, 30*time.Second, "rC resolves the name through the tunnel", func() bool {
		return shortFrom(b.top.RC, "10.99.0.1", namesCamName) == testbed.ClientAAddr
	})
}

// #166: a name of the domain without a record is NXDOMAIN with the zone's SOA and never reaches the upstream resolver: the upstream's
// log has the query for a name outside the zone that was asked after it, and none for the unknown name.
func TestAnUnknownNameOfTheDomainIsNXDOMAINAndNeverReachesTheUpstreamOnTheRealKernel(t *testing.T) {
	b := newNamesBed(t, nil)
	out, err := b.dig("unknown.lab.internal")
	if err != nil || digStatus(out) != "NXDOMAIN" {
		t.Fatalf("unknown.lab.internal: %q %v", out, err)
	}
	if !regexp.MustCompile(`(?m)^lab\.internal\.\s+\d+\s+IN\s+SOA\s+gw\.lab\.internal\.`).MatchString(out) {
		t.Errorf("the NXDOMAIN answer has no SOA of the zone in its authority section:\n%s", out)
	}
	// the AA flag: the gateway answers for the zone itself
	if !regexp.MustCompile(`flags:[^;]* aa[ ;]`).MatchString(out) {
		t.Errorf("the answer is not authoritative:\n%s", out)
	}
	// the positive control: a name outside every zone, asked after the unknown one, goes upstream and is in its log, so the log is
	// written and the unknown name would be there if it had been forwarded
	marker := "after-unknown.example.test"
	if got := b.addrOf(marker); got != "203.0.113.77" {
		t.Fatalf("%s: %q", marker, got)
	}
	waitFor(t, 10*time.Second, "the upstream logs the query for "+marker, func() bool {
		raw, _ := os.ReadFile(b.upstreamLog)
		return strings.Contains(string(raw), marker)
	})
	raw, err := os.ReadFile(b.upstreamLog)
	if err != nil {
		t.Fatal(err)
	}
	// only the unknown name: the device's name may have gone upstream while the bed waited for the proxy to take the new zone
	if strings.Contains(string(raw), "unknown.lab.internal") {
		t.Errorf("the unknown name of the zone reached the upstream resolver:\n%s", raw)
	}
}

// #166: AAAA of the device's name is NOERROR without an answer (NODATA), not NXDOMAIN, and the PTR of its address is its name.
func TestAAAAOfADeviceNameIsEmptyAndItsAddressHasAPTROnTheRealKernel(t *testing.T) {
	b := newNamesBed(t, nil)
	out, err := b.dig(namesCamName, "AAAA")
	if err != nil || digStatus(out) != "NOERROR" || digAnswers(out) != "0" {
		t.Errorf("AAAA of %s: %q %v", namesCamName, out, err)
	}
	if got := ptrFrom(b.top.A, testbed.LAN0Gateway, testbed.ClientAAddr); got != namesCamName+"." {
		t.Errorf("the PTR of %s is %q, want %s.", testbed.ClientAAddr, got, namesCamName)
	}
	if got := ptrFrom(b.top.A, testbed.LAN0Gateway, testbed.LAN0Gateway); got != "gw.lab.internal." {
		t.Errorf("the PTR of the gateway's address is %q", got)
	}
	// the A record carries the short TTL of the zone
	out, err = b.dig(namesCamName, "+noall", "+answer")
	if f := strings.Fields(out); err != nil || len(f) < 2 || f[1] != "60" {
		t.Errorf("the TTL of the device's name: %q %v", out, err)
	}
}

// #166: the device moves to another address of its network (here by hand, as a device with a static address does; the lease case is
// the engine's DHCP test): within ten seconds, well inside the TTL of 60 s, the name resolves to the new address, without an apply, and
// it stays there while the old neighbor entry is still in the table.
func TestADeviceNameFollowsTheDevicesNewAddressOnTheRealKernel(t *testing.T) {
	b := newNamesBed(t, nil)
	rev := b.g.activeID()
	const moved = "10.10.0.21"
	t.Cleanup(func() {
		_, _ = b.top.A.Run(context.Background(), "ip", "addr", "del", moved+"/24", "dev", "eth0")
		_, _ = b.top.A.Run(context.Background(), "ip", "addr", "add", testbed.ClientAAddr+"/24", "dev", "eth0")
		_, _ = b.top.A.Run(context.Background(), "ip", "route", "replace", "default", "via", testbed.LAN0Gateway)
	})
	b.top.A.Must("ip", "addr", "del", testbed.ClientAAddr+"/24", "dev", "eth0")
	b.top.A.Must("ip", "addr", "add", moved+"/24", "dev", "eth0")
	start := time.Now()
	if !pingOK(b.top.A, "", testbed.LAN0Gateway) {
		t.Fatal("A does not reach the gateway from its new address")
	}
	waitFor(t, 10*time.Second, "the name resolves to the new address", func() bool { return b.addrOf(namesCamName) == moved })
	t.Logf("the name followed the new address after %v", time.Since(start).Round(100*time.Millisecond))
	for i := 0; i < 5; i++ {
		time.Sleep(time.Second)
		if got := b.addrOf(namesCamName); got != moved {
			t.Fatalf("poll %d after the move: %q, want %s", i+1, got, moved)
		}
	}
	if got := ptrFrom(b.top.A, testbed.LAN0Gateway, moved); got != namesCamName+"." {
		t.Errorf("the PTR of the new address: %q", got)
	}
	if b.g.activeID() != rev {
		t.Errorf("the move made a revision: %d → %d", rev, b.g.activeID())
	}
}

// #166: the DNS faults apply to the gateway's own names like to any other: an NXDOMAIN fault on the device's name breaks it for the
// clients of the fault's network, a wrong answer points it elsewhere, and the name resolves again when the overlay goes.
func TestADNSFaultBreaksADeviceNameOnTheRealKernel(t *testing.T) {
	b := newNamesBed(t, nil)
	id := b.overlay(t, `{"target":{"network":"IoT"},"dns":{"action":"nxdomain","names":["`+namesCamName+`"]}}`)
	waitFor(t, 20*time.Second, "the fault makes the device's name NXDOMAIN", func() bool {
		out, err := b.dig(namesCamName)
		return err == nil && digStatus(out) == "NXDOMAIN"
	})
	if got := b.addrOf("gw.lab.internal"); got != testbed.LAN0Gateway {
		t.Errorf("a name of the zone the fault does not name: %q", got)
	}
	b.remove(t, id)
	waitFor(t, 20*time.Second, "the name resolves again", func() bool { return b.addrOf(namesCamName) == testbed.ClientAAddr })

	id = b.overlay(t, `{"target":{"network":"IoT"},"dns":{"action":"wrong_answer","answers":["10.10.0.99"],"names":["`+namesCamName+`"]}}`)
	waitFor(t, 20*time.Second, "the wrong answer", func() bool { return b.addrOf(namesCamName) == "10.10.0.99" })
	b.remove(t, id)
	waitFor(t, 20*time.Second, "the right answer again", func() bool { return b.addrOf(namesCamName) == testbed.ClientAAddr })
}

// #166: a WireGuard hub with a domain: the export of a client as the UI writes it (no dns block) names the domain after the hub's address,
// the proxy answers the client's name (its label in the hub's domain, at its tunnel address) for a device of a LAN, and the client
// resolves gw.<domain> through its tunnel. The CI image has no resolvconf, so the DNS line is taken out before wg-quick up.
func TestAWireGuardDomainAnswersItsClientsOnTheRealKernel(t *testing.T) {
	b := newNamesBed(t, map[string]any{"networks": map[string]any{
		hubID: map[string]any{"dns": map[string]any{"domain": "vpn.internal"}, "clients": map[string]any{
			namesRCID: map[string]any{"name": "rC", "address": "10.99.0.4", "keepalive": "1s", "key": map[string]any{"mode": "generated"}},
		}}}})
	r := b.g.do("GET", "/networks/lab-hub/clients/rC/export", nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if !regexp.MustCompile(`(?m)^DNS = 10\.99\.0\.1, vpn\.internal$`).Match(r.Body) {
		t.Fatalf("the export does not carry the hub's domain:\n%s", r.Body)
	}
	conf := filepath.Join(t.TempDir(), "wgrc.conf")
	if err := os.WriteFile(conf, []byte(withoutLines(string(r.Body), "DNS =")), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "A resolves the client's name", func() bool { return b.addrOf("rc.vpn.internal") == "10.99.0.4" })
	b.top.RC.Must("wg-quick", "up", conf)
	waitFor(t, 30*time.Second, "rC resolves the hub's gw name through its tunnel", func() bool {
		return shortFrom(b.top.RC, "10.99.0.1", "gw.vpn.internal") == "10.99.0.1"
	})
	if got := shortFrom(b.top.RC, "10.99.0.1", namesCamName); got != testbed.ClientAAddr {
		t.Errorf("rC resolves the device of IoT to %q", got)
	}
	if got := ptrFrom(b.top.RC, "10.99.0.1", "10.99.0.4"); got != "rc.vpn.internal." {
		t.Errorf("the PTR of the client's tunnel address: %q", got)
	}
}

// #167: a WireGuard client renamed through a revision keeps its tunnel, and its DNS name follows the name: the client is
// up from its export, rC is renamed to rD, and after the apply rd.vpn.internal resolves to its tunnel address (from A and
// through the tunnel), rc.vpn.internal is NXDOMAIN, the PTR of the tunnel address is the new name, the gateway has the same
// peer, and the file exported before the rename still carries traffic: the device needs no new export.
func TestARenamedWireGuardClientKeepsItsTunnelAndItsDNSNameFollowsOnTheRealKernel(t *testing.T) {
	b := newNamesBed(t, map[string]any{"networks": map[string]any{
		hubID: map[string]any{"dns": map[string]any{"domain": "vpn.internal"}, "clients": map[string]any{
			namesRCID: map[string]any{"name": "rC", "address": "10.99.0.4", "keepalive": "1s", "key": map[string]any{"mode": "generated"}},
		}}}})
	r := b.g.do("GET", "/networks/lab-hub/clients/rC/export", nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	conf := filepath.Join(t.TempDir(), "wgrc.conf")
	if err := os.WriteFile(conf, []byte(withoutLines(string(r.Body), "DNS =")), 0o600); err != nil {
		t.Fatal(err)
	}
	b.top.RC.Must("wg-quick", "up", conf)
	waitFor(t, 30*time.Second, "rC reaches the hub through its tunnel", func() bool { return pingOK(b.top.RC, "", "10.99.0.1") })
	waitFor(t, 30*time.Second, "A resolves the client's name", func() bool { return b.addrOf("rc.vpn.internal") == "10.99.0.4" })
	peers := b.top.GW.Must("wg", "show", "wg-lab-hub", "peers")

	if r := b.g.apply(b.g.mustPatch(map[string]any{"networks": map[string]any{hubID: map[string]any{"clients": map[string]any{
		namesRCID: map[string]any{"name": "rD"},
	}}}})); r.Status != 200 {
		t.Fatalf("the rename: %d %s", r.Status, r.Body)
	}
	waitFor(t, 30*time.Second, "A resolves the client's new name", func() bool { return b.addrOf("rd.vpn.internal") == "10.99.0.4" })
	if got := shortFrom(b.top.RC, "10.99.0.1", "rd.vpn.internal"); got != "10.99.0.4" {
		t.Errorf("the client resolves its new name through its tunnel to %q", got)
	}
	if out, err := b.dig("rc.vpn.internal"); err != nil || digStatus(out) != "NXDOMAIN" {
		t.Errorf("the old name after the rename (%v):\n%s", err, out)
	}
	if got := ptrFrom(b.top.RC, "10.99.0.1", "10.99.0.4"); got != "rd.vpn.internal." {
		t.Errorf("the PTR of the client's tunnel address: %q", got)
	}
	// the same peer, and the file exported before the rename carries traffic
	if after := b.top.GW.Must("wg", "show", "wg-lab-hub", "peers"); after != peers {
		t.Errorf("the peers of the hub changed with the rename:\n%s\n---\n%s", peers, after)
	}
	if !pingOK(b.top.RC, "", "10.99.0.1") {
		t.Errorf("no traffic through the file exported before the rename\n%s", b.top.GW.Must("wg", "show"))
	}
	if c := b.g.do("GET", "/networks/lab-hub/clients/rD", nil, nil, nil); c.Status != 200 || c.json(t)["id"] != namesRCID {
		t.Errorf("the renamed client: %d %s", c.Status, c.Body)
	}
}

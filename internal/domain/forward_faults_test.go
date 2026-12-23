package domain

import (
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// Faults on forwarded connections (M35b, D43): a connection that reaches a target through a port forward is
// matched with the target as responder, as the access rules match it (ForwardedDecision): the target's subject
// is the source of the query, the peer its destination, the target port its port, and the management network is
// not behind the uplink. Only the families impairment and mtu apply; DNS, TLS, time and DHCP concern what the
// device asks for itself.
//
// World.ForwardedFaults(ForwardedQuery, AccessFacts) []FamilyResult is the domain's answer for a forwarded
// connection (the counterpart of ForwardedDecision), which explain and the compiler's tests compare with. The
// tests reach it through an interface, so the package compiles before it exists and the tests fail on it.

type forwardedFaulter interface {
	ForwardedFaults(q ForwardedQuery, f AccessFacts) []FamilyResult
}

func forwardedFaults(t *testing.T, w *World, q ForwardedQuery, f AccessFacts) []FamilyResult {
	t.Helper()
	ff, ok := any(w).(forwardedFaulter)
	if !ok {
		t.Fatal("World has no method ForwardedFaults(ForwardedQuery, AccessFacts) []FamilyResult (M35b)")
	}
	return ff.ForwardedFaults(q, f)
}

// fwdOverlay is an active overlay of a kind with a target and a body, both JSON.
func fwdOverlay(t *testing.T, id, kind, target, body string, age int) model.Overlay {
	t.Helper()
	raw := `{"id": "` + id + `", "kind": "` + kind + `", "target": ` + target + `, "` + kind + `": ` + body +
		`, "owner": {"type": "user", "id": "test"}, "created_at": "2026-12-23T10:00:00Z", "updated_at": "2026-12-23T10:0` + string(rune('0'+age)) + `:00Z"}`
	var o model.Overlay
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return o
}

// The overlay ids of these tests.
const (
	idOvA = "b0000000-0000-4000-8000-00000000000a"
	idOvB = "b0000000-0000-4000-8000-00000000000b"
	idOvC = "b0000000-0000-4000-8000-00000000000c"
	idOvD = "b0000000-0000-4000-8000-00000000000d"
	idOvE = "b0000000-0000-4000-8000-00000000000e"
	idOvF = "b0000000-0000-4000-8000-00000000000f"
)

// webQuery is a connection from peer through the example's forward (tcp/8080 on the uplink to esp32-42:80).
func webQuery(f Forward, peer string) ForwardedQuery {
	return ForwardedQuery{Forward: f, Target: netip.MustParseAddr("10.10.0.42"), Network: idIoT,
		Peer: netip.MustParseAddr(peer), Protocol: "tcp", Port: 8080}
}

func winnerID(rs []FamilyResult, family string) string {
	if c := Winner(rs, family); c != nil {
		return c.ID
	}
	return ""
}

var fwdMgmt = []netip.Prefix{netip.MustParsePrefix("192.168.56.0/24")}

// The winner across the scopes, with the selectors in the responder form: the example's device fault beats the
// network fault of IoT and the global one; a device fault on the peer and the target port (level 1) beats it,
// one on the external port does not select the connection; a group fault loses against the device's, the
// network fault wins for an address target nobody owns, the global one where nothing else selects the target.
func TestTheFaultsOfAForwardedConnectionAreResolvedWithTheTargetAsResponder(t *testing.T) {
	w, f := forwardWorld(t, nil)
	rs := forwardedFaults(t, w, webQuery(f, "198.51.100.7"), AccessFacts{Management: fwdMgmt})
	if got := winnerID(rs, FamilyImpairment); got != idFaultDev {
		t.Fatalf("the winner for esp32-42 as responder: %q, want the device fault %s (%+v)", got, idFaultDev, rs)
	}
	// the global fault of 203.0.113.0/24 names a destination: a peer there is selected, but the device fault is more specific
	if got := winnerID(forwardedFaults(t, w, webQuery(f, "203.0.113.9"), AccessFacts{}), FamilyImpairment); got != idFaultDev {
		t.Errorf("a peer in 203.0.113.0/24: %q, want %s", got, idFaultDev)
	}

	byPort := fwdOverlay(t, idOvA, "fault", `{"device": "`+idESP+`"}`, `{"destination": {"cidr": "198.51.100.0/24"}, "protocol": "tcp", "ports": [80], "latency": "5ms"}`, 1)
	external := fwdOverlay(t, idOvB, "fault", `{"device": "`+idESP+`"}`, `{"protocol": "tcp", "ports": [8080], "latency": "6ms"}`, 2)
	group := fwdOverlay(t, idOvC, "fault", `{"group": "`+idSensors+`"}`, `{"latency": "7ms"}`, 3)
	w, f = forwardWorld(t, nil, byPort, external, group)
	if got := winnerID(forwardedFaults(t, w, webQuery(f, "198.51.100.7"), AccessFacts{}), FamilyImpairment); got != idOvA {
		t.Errorf("the device fault on the peer and the target port: %q, want %s", got, idOvA)
	}
	// another peer: the fault on the external port does not select it; of the overlays the group's is left
	// (overlays before configured faults, D24)
	if got := winnerID(forwardedFaults(t, w, webQuery(f, "8.8.8.8"), AccessFacts{}), FamilyImpairment); got != idOvC {
		t.Errorf("another peer: %q, want the group overlay %s", got, idOvC)
	}

	// an address target that no device owns: its network, and without a network fault the global one
	addr := Forward{ID: idNew, Protocol: "tcp", Entry: EntryUplink, ExtFrom: 9000, ExtTo: 9000, TgtFrom: 22, TgtTo: 22, Enabled: true, Address: netip.MustParseAddr("10.10.0.20")}
	q := ForwardedQuery{Forward: addr, Target: addr.Address, Network: idIoT, Peer: netip.MustParseAddr("198.51.100.7"), Protocol: "tcp", Port: 9000}
	w, _ = forwardWorld(t, nil)
	if got := winnerID(forwardedFaults(t, w, q, AccessFacts{}), FamilyImpairment); got != idFaultNet {
		t.Errorf("an address target nobody owns: %q, want the network fault %s", got, idFaultNet)
	}
	global := fwdOverlay(t, idOvD, "fault", `{"global": true}`, `{"latency": "8ms"}`, 4)
	w, _ = forwardWorld(t, func(c *model.Configuration) { c.Faults = nil; c.Scenarios = nil }, global)
	if got := winnerID(forwardedFaults(t, w, q, AccessFacts{}), FamilyImpairment); got != idOvD {
		t.Errorf("an address target with only a global fault: %q, want %s", got, idOvD)
	}
	// an address target that a device owns is that device
	w, _ = forwardWorld(t, nil)
	owned := q
	owned.Target, owned.Device = netip.MustParseAddr("10.10.0.42"), idESP
	owned.Forward.Address = owned.Target
	if got := winnerID(forwardedFaults(t, w, owned, AccessFacts{}), FamilyImpairment); got != idFaultDev {
		t.Errorf("an address target esp32-42 owns: %q, want its device fault %s", got, idFaultDev)
	}
}

// The responder query is the query of World.Resolve with the target's subject as the source: the winner of
// ForwardedFaults is the winner Resolve gives that query, in every family that applies.
func TestForwardedFaultsAreTheResolutionOfTheResponderQuery(t *testing.T) {
	ovs := []model.Overlay{
		fwdOverlay(t, idOvA, "fault", `{"device": "`+idESP+`"}`, `{"destination": {"uplink": true}, "latency": "5ms"}`, 1),
		fwdOverlay(t, idOvB, "fault", `{"network": "`+idIoT+`"}`, `{"protocol": "tcp", "port_ranges": [{"from": 70, "to": 90}], "loss": "1%"}`, 2),
		fwdOverlay(t, idOvC, "fault", `{"global": true}`, `{"family": "mtu", "destination": {"cidr": "198.51.100.0/24"}, "mtu": {"size": 1300, "mode": "icmp"}}`, 3),
	}
	for n := 0; n <= len(ovs); n++ {
		w, f := forwardWorld(t, nil, ovs[:n]...)
		for _, peer := range []string{"198.51.100.7", "8.8.8.8", "192.168.56.9", "203.0.113.9"} {
			q := webQuery(f, peer)
			got := forwardedFaults(t, w, q, AccessFacts{Management: fwdMgmt})
			want := w.Resolve(Query{Source: Subject{Device: idESP, Network: idIoT, IP: q.Target}, DestIP: q.Peer, Protocol: "tcp", Port: 80, NotUplink: fwdMgmt})
			for _, fam := range []string{FamilyImpairment, FamilyMTU} {
				if g, w := winnerID(got, fam), winnerID(want, fam); g != w {
					t.Errorf("%d overlays, peer %s, %s: ForwardedFaults says %q, Resolve %q", n, peer, fam, g, w)
				}
			}
		}
	}
}

// A destination `uplink` matches the peers behind the uplink, not a peer of the management network (the
// management prefixes of the facts), in Resolve with Query.NotUplink as in ForwardedFaults.
func TestAnUplinkDestinationOfAFaultDoesNotMatchAManagementPeer(t *testing.T) {
	up := fwdOverlay(t, idOvA, "fault", `{"device": "`+idESP+`"}`, `{"destination": {"uplink": true}, "latency": "300ms"}`, 1)
	w, f := forwardWorld(t, nil, up)
	if got := winnerID(forwardedFaults(t, w, webQuery(f, "198.51.100.7"), AccessFacts{Management: fwdMgmt}), FamilyImpairment); got != idOvA {
		t.Errorf("a peer behind the uplink: %q, want the uplink fault %s", got, idOvA)
	}
	if got := winnerID(forwardedFaults(t, w, webQuery(f, "192.168.56.9"), AccessFacts{Management: fwdMgmt}), FamilyImpairment); got == idOvA {
		t.Errorf("a peer in the management network is matched by the destination uplink")
	}
	sub := Subject{Device: idESP, Network: idIoT, IP: netip.MustParseAddr("10.10.0.42")}
	mgmtPeer := Query{Source: sub, DestIP: netip.MustParseAddr("192.168.56.9"), Protocol: "tcp", Port: 80, NotUplink: fwdMgmt}
	if got := winnerID(w.Resolve(mgmtPeer), FamilyImpairment); got == idOvA {
		t.Errorf("Resolve matches a management peer with the destination uplink despite NotUplink")
	}
	upPeer := mgmtPeer
	upPeer.DestIP = netip.MustParseAddr("198.51.100.7")
	if got := winnerID(w.Resolve(upPeer), FamilyImpairment); got != idOvA {
		t.Errorf("Resolve: a peer behind the uplink: %q, want %s", got, idOvA)
	}
}

// Only the families impairment and mtu apply to a forwarded connection: the DNS fault, the TLS case, the time
// fault and the DHCP state of the target, which Resolve finds for the same query, are left out, and a profile
// applies with its impairment (and mtu) part only.
func TestOnlyTheImpairmentAndTheMTUFamilyApplyToAForwardedConnection(t *testing.T) {
	esp := `{"device": "` + idESP + `"}`
	ovs := []model.Overlay{
		fwdOverlay(t, idOvA, "dns", esp, `{"action": "nxdomain"}`, 1),
		fwdOverlay(t, idOvB, "tls", esp, `{"case": "expired", "ports": [80]}`, 2),
		fwdOverlay(t, idOvC, "time", esp, `{"offset": "1h", "protocol": "tcp", "ports": [80]}`, 3),
		fwdOverlay(t, idOvD, "dhcp", esp, `{"action": "silence"}`, 4),
		fwdOverlay(t, idOvE, "profile", esp, `"`+idProfile+`"`, 5),
		fwdOverlay(t, idOvF, "fault", esp, `{"family": "mtu", "mtu": {"size": 1300, "mode": "icmp"}}`, 6),
	}
	w, f := forwardWorld(t, nil, ovs...)
	q := webQuery(f, "198.51.100.7")
	all := w.Resolve(Query{Source: Subject{Device: idESP, Network: idIoT, IP: q.Target}, DestIP: q.Peer, Protocol: "tcp", Port: 80, NotUplink: fwdMgmt})
	have := map[string]bool{}
	for _, r := range all {
		if r.Winner != nil {
			have[r.Family] = true
		}
	}
	for _, fam := range []string{FamilyDNS, FamilyDHCP} {
		if !have[fam] {
			t.Fatalf("the fixture does not give the target a winner of %s for the query: %+v", fam, all)
		}
	}
	got := forwardedFaults(t, w, q, AccessFacts{Management: fwdMgmt})
	var fams []string
	for _, r := range got {
		fams = append(fams, r.Family)
		if r.Family != FamilyImpairment && r.Family != FamilyMTU {
			t.Errorf("the family %s applies to a forwarded connection: %+v", r.Family, r.Winner)
		}
	}
	// the profile slow-dns-lte is an overlay: its impairment part wins over the configured device fault (D24)
	if c := Winner(got, FamilyImpairment); c == nil || c.ID != idOvE || c.ProfileID != idProfile {
		t.Errorf("the impairment winner: %+v, want the impairment part of the profile overlay %s", c, idOvE)
	}
	if got := winnerID(got, FamilyMTU); got != idOvF {
		t.Errorf("the mtu winner: %q, want %s", got, idOvF)
	}
	if len(fams) == 0 || strings.Contains(strings.Join(fams, ","), FamilyTunnel) {
		t.Errorf("families %v", fams)
	}
}

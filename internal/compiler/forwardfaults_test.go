package compiler

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// Faults on forwarded connections (M35b, D43): a connection that reaches a target through a port forward is
// classified with the target as responder (the target's subject stands where the initiator stands), from its
// first packet, with the direction of the device (upload is what the device sends, the conntrack reply
// direction), for the families impairment and mtu. The tests send packets through the compiled prerouting hook
// (nfteval_test.go), so they hold whatever chain or map the classification of the responder uses.

// The peers and entry addresses of forwardWorld: a server behind the uplink and a host of the management
// network.
const (
	peerUplink = "198.51.100.7"
	peerMgmt   = "192.168.56.20"
	entryUp    = "203.0.113.1"
	entryMgmt  = "192.168.56.1"
)

// forwarded opens a forwarded connection of forwardWorld: from the peer to the entry address of the forward's
// side on the external port.
func forwarded(proto, peer, entry string, port int) *nftConn {
	return newConn(proto, peer, 40123, entry, port)
}

// entryIf is the interface a forward's connections come in on in forwardWorld.
func entryIf(entry string) string {
	if entry == entryMgmt {
		return "mgmt0"
	}
	return "wan0"
}

// bridgeOf is the bridge of a target address in forwardWorld.
func bridgeOf(a netip.Addr) string {
	if netip.MustParsePrefix("10.20.0.0/24").Contains(a) {
		return "br-lab"
	}
	return "br-iot"
}

// The faults of the targets: a device fault for esp32-42 (web), the group sensors for esp32-43 (mgmt), the
// network Lab for lab-host (range) and the global one for 10.10.0.77, an address no device owns (addr). Each
// marks the first packet of its forward's connections and every later one, with the direction of the device:
// what comes from the peer is the device's download, its answers its upload; the mark chain counts them so.
func TestTheFaultsOfTheTargetMarkAForwardedConnectionFromItsFirstPacket(t *testing.T) {
	w := forwardWorld(t)
	global := w.overlay(`{target: {global: true}, fault: {latency: 5ms}}`, 0)
	network := w.overlay(`{target: {network: Lab}, fault: {latency: 70ms}}`, time.Second)
	group := w.overlay(`{target: {group: sensors}, fault: {latency: 50ms}}`, 2*time.Second)
	device := w.overlay(`{target: {device: esp32-42}, fault: {latency: 100ms}}`, 3*time.Second)
	tg := w.compile(nil)
	if tg.HasErrors() {
		t.Fatalf("problems: %+v", tg.Problems)
	}
	e := newEval(t, tg)
	for _, c := range []struct {
		name, proto, peer, entry string
		port                     int
		target                   string
		targetPort               int
		winner                   model.Overlay
	}{
		{"web (device)", "tcp", peerUplink, entryUp, 8080, "10.10.0.42", 80, device},
		{"mgmt (group)", "tcp", peerMgmt, entryMgmt, 8443, "10.10.0.43", 443, group},
		{"range (network)", "udp", peerUplink, entryUp, 8002, "10.20.0.50", 9002, network},
		{"addr (global)", "tcp", peerUplink, entryUp, 2222, "10.10.0.77", 22, global},
	} {
		f := faultOf(t, tg, c.winner.Id.String(), "")
		conn := forwarded(c.proto, c.peer, c.entry, c.port)
		first := e.send(conn, "original", entryIf(c.entry), 0)
		if !conn.dnat || conn.replySrc.String() != c.target || conn.replySport != c.targetPort {
			t.Fatalf("%s: the DNAT sends to %s:%d, want %s:%d", c.name, conn.replySrc, conn.replySport, c.target, c.targetPort)
		}
		if first.ID() != f.ID || !first.Download() {
			t.Errorf("%s: the first packet has the mark 0x%08x (id %d, download %v), want the fault %d as download (0x%08x)",
				c.name, first.Mark, first.ID(), first.Download(), f.ID, MarkOf(f.ID, Download))
		}
		if !first.Counted(f.CounterDown) || first.Counted(f.CounterUp) {
			t.Errorf("%s: the first packet is counted in %v, want the download counter %s only", c.name, first.Counters, f.CounterDown)
		}
		reply := e.send(conn, "reply", bridgeOf(conn.replySrc), 0)
		if reply.ID() != f.ID || reply.Download() {
			t.Errorf("%s: the device's answer has the mark 0x%08x, want the fault %d as upload (0x%08x)", c.name, reply.Mark, f.ID, MarkOf(f.ID, Upload))
		}
		if !reply.Counted(f.CounterUp) || reply.Counted(f.CounterDown) {
			t.Errorf("%s: the device's answer is counted in %v, want the upload counter %s only", c.name, reply.Counters, f.CounterUp)
		}
		later := e.send(conn, "original", entryIf(c.entry), 0)
		if later.ID() != f.ID || !later.Download() {
			t.Errorf("%s: a later packet from the peer has the mark 0x%08x, want 0x%08x", c.name, later.Mark, MarkOf(f.ID, Download))
		}
		// the tc class of the mark is the class of the fault's direction
		if reply.Mark&MarkMask != MarkOf(f.ID, Upload) || first.Mark&MarkMask != MarkOf(f.ID, Download) {
			t.Errorf("%s: the marks under the filter's mask 0x%x: %#x and %#x", c.name, MarkMask, reply.Mark&MarkMask, first.Mark&MarkMask)
		}
	}
	// the device's own connection keeps the initiator's direction
	own := newConn("tcp", "10.10.0.42", 40000, peerUplink, 443)
	f := faultOf(t, tg, device.Id.String(), "")
	if o := e.send(own, "original", "br-iot", 0); o.ID() != f.ID || o.Download() {
		t.Errorf("the device's own connection: 0x%08x, want 0x%08x", o.Mark, MarkOf(f.ID, Upload))
	}
	if o := e.send(own, "reply", "wan0", 0); o.ID() != f.ID || !o.Download() {
		t.Errorf("the answer to the device's own connection: 0x%08x, want 0x%08x", o.Mark, MarkOf(f.ID, Download))
	}
}

// The duplication draws by the direction of the device too: a fault that duplicates the device's upload
// duplicates its answers on a forwarded connection, not what the peer sends it, and the other way round.
func TestADuplicatingFaultDrawsWithTheDirectionOfTheDeviceOnAForwardedConnection(t *testing.T) {
	for _, c := range []struct {
		fault               string
		fromPeer, fromOwner bool
	}{
		{`{target: {device: esp32-42}, fault: {upload: {duplicate: 100%}, download: {latency: 10ms}}}`, false, true},
		{`{target: {device: esp32-42}, fault: {download: {duplicate: 100%}, upload: {latency: 10ms}}}`, true, false},
	} {
		w := forwardWorld(t)
		w.overlay(c.fault, 0)
		tg := w.compile(nil)
		if tg.HasErrors() {
			t.Fatalf("problems: %+v", tg.Problems)
		}
		e := newEval(t, tg)
		conn := forwarded("tcp", peerUplink, entryUp, 8080)
		if o := e.send(conn, "original", "wan0", 0); o.Dup() != c.fromPeer {
			t.Errorf("%s: the peer's packet duplicated %v, want %v (mark 0x%08x)", c.fault, o.Dup(), c.fromPeer, o.Mark)
		}
		if o := e.send(conn, "reply", "br-iot", 0); o.Dup() != c.fromOwner {
			t.Errorf("%s: the device's answer duplicated %v, want %v (mark 0x%08x)", c.fault, o.Dup(), c.fromOwner, o.Mark)
		}
		// the device's own connection: what it sends is its upload
		own := newConn("tcp", "10.10.0.42", 40000, peerUplink, 443)
		if o := e.send(own, "original", "br-iot", 0); o.Dup() != c.fromOwner {
			t.Errorf("%s: the device's own packet duplicated %v, want %v", c.fault, o.Dup(), c.fromOwner)
		}
	}
}

// m35bWorld is forwardWorld (or, without forwards, its configuration without them) with faults of every
// family the targets and other devices can have, a service namespace for the redirects of DNS, NTP and TLS.
func m35bWorld(t *testing.T, forwards bool) (*faultWorld, *Target) {
	t.Helper()
	w := accessWorld(t)
	if forwards {
		w = forwardWorld(t)
	}
	w.overlay(`{target: {global: true}, fault: {latency: 5ms}}`, 0)
	w.overlay(`{target: {network: Lab}, fault: {latency: 70ms, rate: 1Mbit}}`, time.Second)
	w.overlay(`{target: {device: esp32-42}, fault: {upload: {latency: 100ms, duplicate: 1%}, download: {latency: 100ms}}}`, 2*time.Second)
	w.overlay(`{target: {device: esp32-43}, fault: {family: mtu, mtu: {size: 1300, mode: icmp}}}`, 3*time.Second)
	w.overlay(`{target: {device: esp32-43}, tls: {case: expired}}`, 4*time.Second)
	w.overlay(`{target: {device: lab-host}, time: {offset: 1h}}`, 5*time.Second)
	w.overlay(`{target: {device: esp32-42}, dns: {action: nxdomain}}`, 6*time.Second)
	tg := w.compile(func(in *Input) { in.ServiceNS = ServiceNSDefault })
	if tg.HasErrors() {
		t.Fatalf("problems: %+v", tg.Problems)
	}
	return w, tg
}

// keyed describes an outcome independent of the numbers the compile gave the faults: the fault of the id
// with its direction, the PMTU fault whose counters counted, the duplication bit and the counters.
func keyed(tg *Target, o nftOutcome) string {
	fault := "-"
	if f, ok := faultByID(tg, o.ID()); ok && o.ID() != 0 {
		fault = f.Key
	}
	var pmtu []string
	for _, p := range tg.PMTU {
		if o.Counted(p.CounterUp) || o.Counted(p.CounterDown) {
			pmtu = append(pmtu, p.Key)
		}
	}
	counters := append([]string(nil), o.Counters...)
	slices.Sort(counters)
	return fmt.Sprintf("fault %s download %v dup %v pmtu %v index %d dropped %v counters %v", fault, o.Download(), o.Dup(), pmtu, o.PMTUIndex(), o.Dropped, counters)
}

// Only connections a port forward translated are classified with the target as responder: the redirects of
// the service namespace (DNS, NTP, TLS), which are DNATs too, the device's own connections, connections between
// the test networks, the answers to the gateway's own connections, the control plane from the management
// network and connections from behind the uplink that no forward translates are classified exactly as without
// a forward, and none of them twice.
func TestOnlyConnectionsThroughAForwardAreClassifiedAsResponder(t *testing.T) {
	_, with := m35bWorld(t, true)
	_, without := m35bWorld(t, false)
	ew, eo := newEval(t, with), newEval(t, without)
	type pkt struct {
		dir, iif string
	}
	for _, c := range []struct {
		name string
		conn func() *nftConn
		pkts []pkt
	}{
		{"the device's own connection", func() *nftConn { return newConn("tcp", "10.10.0.42", 40000, peerUplink, 8883) },
			[]pkt{{"original", "br-iot"}, {"reply", "wan0"}, {"original", "br-iot"}}},
		{"DNS to the gateway (the service redirect)", func() *nftConn { return newConn("udp", "10.10.0.42", 40001, "10.10.0.1", 53) },
			[]pkt{{"original", "br-iot"}, {"reply", "svc0"}}},
		{"DNS to a resolver behind the uplink", func() *nftConn { return newConn("udp", "10.10.0.42", 40002, "8.8.8.8", 53) },
			[]pkt{{"original", "br-iot"}, {"reply", "wan0"}}},
		{"NTP of a device with a time fault (the NTP redirect)", func() *nftConn { return newConn("udp", "10.20.0.50", 40003, "192.0.2.123", 123) },
			[]pkt{{"original", "br-lab"}, {"reply", "svc0"}}},
		{"NTP to the gateway", func() *nftConn { return newConn("udp", "10.20.0.50", 40004, "10.20.0.1", 123) },
			[]pkt{{"original", "br-lab"}, {"reply", "svc0"}}},
		{"TLS of a device with a TLS case", func() *nftConn { return newConn("tcp", "10.10.0.43", 40005, peerUplink, 443) },
			[]pkt{{"original", "br-iot"}, {"reply", "svc0"}, {"reply", "wan0"}}},
		{"between the test networks", func() *nftConn { return newConn("tcp", "10.20.0.50", 40006, "10.10.0.42", 80) },
			[]pkt{{"original", "br-lab"}, {"reply", "br-iot"}}},
		{"the answer to the gateway's own connection", func() *nftConn {
			c := newConn("tcp", "10.10.0.1", 40007, "10.10.0.42", 80)
			c.natDone = true // the gateway's own packet left through output: prerouting sees the answers only
			return c
		}, []pkt{{"reply", "br-iot"}}},
		{"the control plane from the management network", func() *nftConn { return newConn("tcp", peerMgmt, 40008, entryMgmt, 443) },
			[]pkt{{"original", "mgmt0"}}},
		{"a port of the uplink no forward has", func() *nftConn { return newConn("tcp", peerUplink, 40009, entryUp, 9999) },
			[]pkt{{"original", "wan0"}}},
		{"from behind the uplink straight to a device", func() *nftConn { return newConn("tcp", peerUplink, 40010, "10.10.0.42", 80) },
			[]pkt{{"original", "wan0"}}},
	} {
		cw, co := c.conn(), c.conn()
		for i, p := range c.pkts {
			got, want := keyed(with, ew.send(cw, p.dir, p.iif, 0)), keyed(without, eo.send(co, p.dir, p.iif, 0))
			if got != want {
				t.Errorf("%s, packet %d (%s on %s): with forwards\n  %s\nwithout\n  %s", c.name, i, p.dir, p.iif, got, want)
			}
		}
		if cw.replySrc != co.replySrc || cw.replySport != co.replySport {
			t.Errorf("%s: the NAT sends to %s:%d with forwards, %s:%d without", c.name, cw.replySrc, cw.replySport, co.replySrc, co.replySport)
		}
	}
}

// A forwarded connection gets only the faults of the families impairment and mtu: the TLS case of esp32-43 does
// not send the connection the management forward brings to its port 443 to the TLS responder, the time fault
// of lab-host does not send a forwarded connection to it to the NTP server, and each packet is counted by one
// fault and one PMTU fault at most.
func TestAForwardedConnectionGetsTheImpairmentAndTheMTUFamilyOnly(t *testing.T) {
	_, tg := m35bWorld(t, true)
	e := newEval(t, tg)
	mgmt := forwarded("tcp", peerMgmt, entryMgmt, 8443)
	first := e.send(mgmt, "original", "mgmt0", 0)
	if mgmt.replySrc.String() != "10.10.0.43" || mgmt.replySport != 443 {
		t.Errorf("the management forward sends to %s:%d, want 10.10.0.43:443", mgmt.replySrc, mgmt.replySport)
	}
	var mtu *PMTUFault
	for i := range tg.PMTU {
		mtu = &tg.PMTU[i]
	}
	if mtu == nil {
		t.Fatal("the MTU fault of esp32-43 is not compiled")
	}
	if !first.Counted(mtu.CounterDown) || first.PMTUIndex() != mtu.Index {
		t.Errorf("the MTU fault of esp32-43 on its forwarded connection: %s, want its download counter and index %d", keyed(tg, first), mtu.Index)
	}
	reply := e.send(mgmt, "reply", "br-iot", 0)
	if !reply.Counted(mtu.CounterUp) || reply.PMTUIndex() != mtu.Index {
		t.Errorf("the MTU fault on the device's answer: %s, want its upload counter and index %d", keyed(tg, reply), mtu.Index)
	}
	udp := forwarded("udp", peerUplink, entryUp, 8000)
	e.send(udp, "original", "wan0", 0)
	if udp.replySrc.String() != "10.20.0.50" || udp.replySport != 9000 {
		t.Errorf("the range forward sends to %s:%d, want 10.20.0.50:9000", udp.replySrc, udp.replySport)
	}
	for _, o := range []nftOutcome{first, reply} {
		faults, pmtus := 0, 0
		for _, f := range tg.Faults {
			if o.Counted(f.CounterUp) || o.Counted(f.CounterDown) {
				faults++
			}
		}
		for _, p := range tg.PMTU {
			if o.Counted(p.CounterUp) || o.Counted(p.CounterDown) {
				pmtus++
			}
		}
		if faults > 1 || pmtus > 1 {
			t.Errorf("a packet is classified twice: %s", keyed(tg, o))
		}
	}
}

// prerouting lists the base chains of the prerouting hook by name with their type and priority.
func prerouting(tg *Target) map[string]BaseChain {
	out := map[string]BaseChain{}
	for _, c := range tg.Nft.Chains {
		if c.Base != nil && c.Base.Hook == "prerouting" {
			out[c.Name] = *c.Base
		}
	}
	return out
}

// The classification of the responder needs the target in the reply tuple, which the DNAT writes at -100: it
// runs after the NAT chain and before the routing decision (the end of the hook), in a chain of the prerouting
// hook between -100 and 0 that exists only with an enabled forward. Without an enabled forward the ruleset,
// tc and the routing are those of a configuration without forwards (and so are the golden files of every
// configuration without forwards).
func TestTheResponderClassificationRunsAfterTheDNATAndOnlyWithAnEnabledForward(t *testing.T) {
	_, with := m35bWorld(t, true)
	_, without := m35bWorld(t, false)
	before := prerouting(without)
	var added []string
	for name, b := range prerouting(with) {
		if _, ok := before[name]; ok {
			continue
		}
		added = append(added, name)
		if b.Type != "filter" || b.Prio <= natPriority || b.Prio >= 0 {
			t.Errorf("the chain %s hooks into prerouting as %s at %d: the classification of the responder runs after the DNAT (%d) and before the routing", name, b.Type, b.Prio, natPriority)
		}
	}
	for name := range before {
		if _, ok := prerouting(with)[name]; !ok {
			t.Errorf("the chain %s goes with the forwards", name)
		}
	}
	if len(added) == 0 {
		t.Errorf("no chain of the prerouting hook classifies forwarded connections; the chains are %v", chainNames(with))
	}

	// a disabled forward changes nothing
	w, _ := m35bWorld(t, false)
	w.addForward(fwdOff, `{name: off, protocol: tcp, entry: management, external_port: 9999, target: {device: esp32-42}, enabled: false}`)
	disabled := w.compile(func(in *Input) { in.ServiceNS = ServiceNSDefault })
	a, _ := json.Marshal(without.Nft)
	b, _ := json.Marshal(disabled.Nft)
	if string(a) != string(b) {
		t.Errorf("a disabled forward changes the ruleset:\n%s", diffLines(string(a), string(b)))
	}
	a, _ = json.Marshal([]any{without.TC, without.DupDevs, without.Routes, without.Rules})
	b, _ = json.Marshal([]any{disabled.TC, disabled.DupDevs, disabled.Routes, disabled.Rules})
	if string(a) != string(b) {
		t.Errorf("a disabled forward changes tc or the routing:\n%s", diffLines(string(a), string(b)))
	}
}

// The responder's selectors: the source against the target, the destination against the peer, the ports
// against the target port (not the external one), the protocol as it is.
func TestTheSelectorsOfAFaultMatchAForwardedConnectionInTheResponderForm(t *testing.T) {
	w := forwardWorld(t)
	wrongPort := w.overlay(`{target: {device: esp32-42}, fault: {protocol: tcp, ports: [8080], latency: 1ms}}`, 0)
	byPeer := w.overlay(`{target: {device: esp32-42}, fault: {destination: {cidr: 198.51.100.0/24}, latency: 2ms}}`, time.Second)
	byPort := w.overlay(`{target: {device: esp32-42}, fault: {destination: {cidr: 198.51.100.0/24}, protocol: tcp, ports: [80], latency: 3ms}}`, 2*time.Second)
	udpOnly := w.overlay(`{target: {device: lab-host}, fault: {protocol: udp, port_ranges: [{from: 9001, to: 9002}], latency: 4ms}}`, 3*time.Second)
	tg := w.compile(nil)
	if tg.HasErrors() {
		t.Fatalf("problems: %+v", tg.Problems)
	}
	e := newEval(t, tg)
	for _, c := range []struct {
		name, proto, peer string
		port              int
		want              *model.Overlay
	}{
		{"the target port and the peer", "tcp", peerUplink, 8080, &byPort},
		{"another peer: the port alone does not select it, the external port does not either", "tcp", "8.8.8.8", 8080, nil},
		{"udp to 9001 (external 8001)", "udp", peerUplink, 8001, &udpOnly},
		{"udp to 9000 (external 8000)", "udp", peerUplink, 8000, nil},
		{"udp to 9003 (external 8003)", "udp", peerUplink, 8003, nil},
	} {
		o := e.send(forwarded(c.proto, c.peer, entryUp, c.port), "original", "wan0", 0)
		if c.want == nil {
			if o.ID() != 0 {
				f, _ := faultByID(tg, o.ID())
				t.Errorf("%s: marked by %s", c.name, f.Key)
			}
			continue
		}
		if f := faultOf(t, tg, c.want.Id.String(), ""); o.ID() != f.ID {
			t.Errorf("%s: id %d, want %d (%s)", c.name, o.ID(), f.ID, f.Key)
		}
	}
	_ = wrongPort
	_ = byPeer
}

// A destination `uplink` matches every peer behind the uplink, not a peer of the management network (its
// sources and the interface's subnet), also when allowed_sources is unset or names less than the subnet, as the
// responder form of the access rules does (plan §2.4).
func TestAnUplinkDestinationOfAFaultDoesNotMatchAManagementPeerOfAForwardedConnection(t *testing.T) {
	for name, sources := range map[string]*[]string{"unset": nil, "narrower": ptr([]string{"192.168.56.5/32"}), "the subnet": ptr([]string{"192.168.56.0/24"})} {
		t.Run(name, func(t *testing.T) {
			w := forwardWorld(t)
			w.cfg.Management.AllowedSources = sources
			o43 := w.overlay(`{target: {device: esp32-43}, fault: {destination: {uplink: true}, latency: 300ms}}`, 0)
			o42 := w.overlay(`{target: {device: esp32-42}, fault: {destination: {uplink: true}, latency: 200ms}}`, time.Second)
			tg := w.compile(nil)
			if tg.HasErrors() {
				t.Fatalf("problems: %+v", tg.Problems)
			}
			e := newEval(t, tg)
			for _, peer := range []string{peerMgmt, "192.168.56.5"} {
				if o := e.send(forwarded("tcp", peer, entryMgmt, 8443), "original", "mgmt0", 0); o.ID() != 0 {
					t.Errorf("the uplink fault of esp32-43 marks a forwarded connection from %s: 0x%08x", peer, o.Mark)
				}
			}
			if o := e.send(forwarded("tcp", peerUplink, entryUp, 8080), "original", "wan0", 0); o.ID() != faultOf(t, tg, o42.Id.String(), "").ID {
				t.Errorf("the uplink fault of esp32-42 does not mark a forwarded connection from behind the uplink: 0x%08x", o.Mark)
			}
			// the device's own connection to the uplink stays as it is
			if o := e.send(newConn("tcp", "10.10.0.43", 40000, peerUplink, 443), "original", "br-iot", 0); o.ID() != faultOf(t, tg, o43.Id.String(), "").ID {
				t.Errorf("esp32-43's own connection to the uplink: 0x%08x", o.Mark)
			}
		})
	}
}

// In the two-port topology the management interface's subnet is the uplink's own: a fault with the destination
// `uplink` marks a forwarded connection from a peer in that subnet, and only an allowed source is left out, as
// in the domain layer that explain asks (ForwardedQuery.ResponderQuery).
func TestAnUplinkDestinationOfAFaultMatchesAPeerInTheUplinkSubnetOfATwoPortGateway(t *testing.T) {
	w := forwardWorld(t)
	twoPortNarrow(w)
	o42 := w.overlay(`{target: {device: esp32-42}, fault: {destination: {uplink: true}, latency: 300ms}}`, 0)
	tg := w.compile(nil)
	if tg.HasErrors() {
		t.Fatalf("problems: %+v", tg.Problems)
	}
	f := faultOf(t, tg, o42.Id.String(), "")
	e := newEval(t, tg)
	if o := e.send(forwarded("tcp", "203.0.113.50", entryUp, 8080), "original", "wan0", 0); o.ID() != f.ID || !o.Download() {
		t.Errorf("a forwarded connection from the uplink's subnet: 0x%08x, want 0x%08x", o.Mark, MarkOf(f.ID, Download))
	}
	if o := e.send(forwarded("tcp", "203.0.113.10", entryUp, 8080), "original", "wan0", 0); o.ID() != 0 {
		t.Errorf("a forwarded connection from the allowed source is marked: 0x%08x", o.Mark)
	}
}

// A fault with a hostname destination selects a forwarded connection by the names the target got for the
// peer: the DNS-derived set is looked up with the target (the reply source) and the peer (the original source).
func TestAHostnameFaultMatchesAForwardedConnectionWithTheTargetAsResponder(t *testing.T) {
	w := forwardWorld(t)
	o := w.overlay(`{target: {device: esp32-42}, fault: {destination: {hostname: broker.example.com}, latency: 80ms}}`, 0)
	tg := w.compile(nil)
	if tg.HasErrors() || len(tg.DNSSets) != 1 {
		t.Fatalf("problems %+v, sets %+v", tg.Problems, tg.DNSSets)
	}
	set := tg.DNSSets[0].Name
	e := newEval(t, tg)
	if got := e.send(forwarded("tcp", peerUplink, entryUp, 8080), "original", "wan0", 0); got.ID() != 0 {
		t.Errorf("a forwarded connection from a peer the device did not resolve is marked: 0x%08x", got.Mark)
	}
	// the proxy reports the pair as the device that asked and the address in the answer
	e.sets[set] = []string{"10.10.0.42 . " + peerUplink}
	f := faultOf(t, tg, o.Id.String(), "")
	if got := e.send(forwarded("tcp", peerUplink, entryUp, 8080), "original", "wan0", 0); got.ID() != f.ID || !got.Download() {
		t.Errorf("a forwarded connection from a peer the device resolved: 0x%08x, want 0x%08x", got.Mark, MarkOf(f.ID, Download))
	}
	if got := e.send(newConn("tcp", "10.10.0.42", 40000, peerUplink, 443), "original", "br-iot", 0); got.ID() != f.ID || got.Download() {
		t.Errorf("the device's own connection to the peer: 0x%08x, want 0x%08x", got.Mark, MarkOf(f.ID, Upload))
	}
}

// The compiled classification of forwarded connections gives, for every forward, peer and port, the winners
// the domain layer resolves for the responder query (the target's subject as the source, the peer as the
// destination, the target port, the management network not behind the uplink), as explain asks it
// (World.ForwardedFaults with the engine's facts): random faults of every scope, with and without selectors, of
// the families impairment and mtu, in the three-port topology and in the two-port one with a narrow allowed
// source, where the uplink's own subnet is the uplink.
func TestTheCompiledLookupOfForwardedConnectionsGivesTheResolvedWinner(t *testing.T) {
	templates := []string{
		`{target: {network: IoT}, fault: {latency: 100ms}}`,
		`{target: {network: IoT}, fault: {latency: 90ms, rate: 5Mbit}}`,
		`{target: {network: Lab}, fault: {protocol: udp, port_ranges: [{from: 9001, to: 9002}], loss: 2%}}`,
		`{target: {device: esp32-42}, fault: {protocol: tcp, ports: [80], loss: 5%}}`,
		`{target: {device: esp32-42}, fault: {protocol: tcp, ports: [8080], loss: 6%}}`,
		`{target: {device: esp32-42}, fault: {destination: {cidr: 198.51.100.0/24}, latency: 40ms}}`,
		`{target: {device: esp32-42}, fault: {destination: {uplink: true}, protocol: tcp, ports: [80], latency: 41ms}}`,
		`{target: {device: esp32-43}, fault: {destination: {uplink: true}, latency: 300ms}}`,
		`{target: {device: esp32-43}, fault: {destination: {cidr: 192.168.56.0/24}, latency: 30ms}}`,
		`{target: {device: lab-host}, fault: {protocol: udp, ports: [9003], latency: 9ms}}`,
		`{target: {group: sensors}, fault: {latency: 200ms}}`,
		`{target: {group: sensors}, fault: {destination: {cidr: 8.8.8.0/24}, loss: 1%}}`,
		`{target: {global: true}, fault: {destination: {cidr: 203.0.113.0/24}, loss: 10%}}`,
		`{target: {global: true}, fault: {protocol: tcp, ports: [22], latency: 7ms}}`,
		`{target: {global: true}, fault: {latency: 5ms}}`,
		`{target: {global: true}, fault: {destination: {uplink: true}, latency: 6ms}}`,
		`{target: {device: esp32-42}, fault: {family: mtu, mtu: {size: 1300, mode: icmp}}}`,
		`{target: {group: sensors}, fault: {family: mtu, mtu: {size: 1200, mode: mss_clamp}}}`,
		`{target: {global: true}, fault: {family: mtu, destination: {uplink: true}, mtu: {size: 1400, mode: icmp}}}`,
		`{target: {network: Lab}, fault: {family: mtu, mtu: {size: 1000, mode: blackhole}}}`,
	}
	peers := []string{peerUplink, "203.0.113.50", "203.0.113.10", "8.8.8.8", peerMgmt, "192.168.56.5"}
	rng := rand.New(rand.NewSource(35))
	checked, marked := 0, 0
	for round := 0; round < 40 && !t.Failed(); round++ {
		w := forwardWorld(t)
		if round%4 == 1 {
			// the two-port topology with a narrow allowed source: the uplink's subnet is the uplink
			twoPortNarrow(w)
		}
		perm := rng.Perm(len(templates))
		for i, k := range perm[:1+rng.Intn(8)] {
			w.overlay(templates[k], time.Duration(i)*time.Second)
		}
		if round%3 == 0 {
			w.addConfigFault("00000000-0000-4000-8000-0000000000c1", `{source: {group: sensors}, latency: 30ms}`, -time.Hour)
		}
		tg := w.compile(nil)
		if tg.HasErrors() {
			t.Fatalf("round %d: %+v", round, tg.Problems)
		}
		world, err := domain.NewWorld(w.cfg, w.overlays)
		if err != nil {
			t.Fatal(err)
		}
		idx, _ := domain.BuildIndex(w.cfg)
		facts := explainFacts(tg)
		e := newEval(t, tg)
		for _, f := range domain.Forwards(w.cfg) {
			if _, ok := tg.Forward(f.ID); !f.Enabled || !ok {
				continue
			}
			st := idx.ForwardStatus(f, domain.ForwardFacts{Identity: w.id})
			owner, _ := w.id.OwnerOf(st.Target)
			dev := f.Device
			if dev == "" {
				dev = owner
			}
			entry, iif := entryUp, "wan0"
			if f.Entry == domain.EntryManagement {
				entry, iif = entryMgmt, "mgmt0"
			}
			for _, p := range peers {
				for port := f.ExtFrom; port <= f.ExtTo; port++ {
					q := domain.ForwardedQuery{Forward: f, Target: st.Target, Network: st.Network, Device: owner, Peer: netip.MustParseAddr(p), Protocol: f.Protocol, Port: port}
					res := world.ForwardedFaults(q, facts)
					o := e.send(forwarded(f.Protocol, p, entry, port), "original", iif, 0)
					desc := fmt.Sprintf("round %d: %s from %s to %d", round, f.Name, p, port)
					checkWinner(t, tg, desc, domain.Winner(res, domain.FamilyImpairment), o, dev)
					checkPMTU(t, tg, desc, domain.Winner(res, domain.FamilyMTU), o)
					if o.ID() != 0 {
						marked++
					}
					checked++
				}
			}
		}
	}
	if marked == 0 || marked == checked {
		t.Fatalf("the grid is not useful: %d of %d marked", marked, checked)
	}
	t.Logf("%d forwarded first packets compared", checked)
}

// checkWinner compares the fault id of a packet with the impairment winner of the domain layer.
func checkWinner(t *testing.T, tg *Target, desc string, want *domain.Candidate, o nftOutcome, device string) {
	t.Helper()
	id := o.ID()
	switch {
	case want == nil && id != 0:
		f, _ := faultByID(tg, id)
		t.Errorf("%s: no fault expected, got id %d (%s)", desc, id, f.Key)
	case want != nil && id != 0:
		f, _ := faultByID(tg, id)
		if f.Source != want.ID || f.Layer != string(want.Layer) {
			t.Errorf("%s: want %s:%s, got id %d (%s)", desc, want.Layer, want.ID, id, f.Key)
		}
		if f.Device != "" && f.Device != device {
			t.Errorf("%s: id %d belongs to the device %s, the target is %q", desc, id, f.Device, device)
		}
		if !o.Download() {
			t.Errorf("%s: the peer's packet is marked as the device's upload (0x%08x)", desc, o.Mark)
		}
	case want != nil && id == 0:
		if r, ok := tg.resolveWinnerForTest(*want); !ok || !r.neutral() {
			t.Errorf("%s: want %s:%s, the packet is not marked (0x%08x)", desc, want.Layer, want.ID, o.Mark)
		}
	}
}

// checkPMTU compares the PMTU fault that counted a packet (and its mark index) with the mtu winner.
func checkPMTU(t *testing.T, tg *Target, desc string, want *domain.Candidate, o nftOutcome) {
	t.Helper()
	var got *PMTUFault
	for i := range tg.PMTU {
		if o.Counted(tg.PMTU[i].CounterUp) || o.Counted(tg.PMTU[i].CounterDown) {
			got = &tg.PMTU[i]
		}
	}
	switch {
	case want == nil && got != nil:
		t.Errorf("%s: no MTU fault expected, got %s", desc, got.Key)
	case want == nil && o.PMTUIndex() != 0:
		t.Errorf("%s: no MTU fault expected, the mark has the PMTU index %d", desc, o.PMTUIndex())
	case want != nil && got == nil:
		t.Errorf("%s: want the MTU fault %s:%s, none counted the packet (mark 0x%08x)", desc, want.Layer, want.ID, o.Mark)
	case want != nil:
		if got.Source != want.ID || got.Layer != string(want.Layer) {
			t.Errorf("%s: want the MTU fault %s:%s, got %s", desc, want.Layer, want.ID, got.Key)
		}
		if !o.Counted(got.CounterDown) {
			t.Errorf("%s: the MTU fault counted the peer's packet as the device's upload", desc)
		}
		if got.Index != o.PMTUIndex() {
			t.Errorf("%s: the PMTU index of the mark is %d, the fault's %d", desc, o.PMTUIndex(), got.Index)
		}
	}
}

// The management interface carries the tc tree (and the duplication hook) only while an enabled forward comes
// in from the management side: the device's answers leave through it. It is the tree of the other interfaces,
// with the default class that unmarked traffic (the control plane) takes unshaped.
func TestTheManagementInterfaceCarriesTheTCTreeOnlyWithAManagementForward(t *testing.T) {
	w := forwardWorld(t)
	w.overlay(`{target: {device: esp32-43}, fault: {latency: 100ms, duplicate: 1%}}`, 0)
	tg := w.compile(nil)
	if tg.HasErrors() {
		t.Fatalf("problems: %+v", tg.Problems)
	}
	if !slices.Contains(tg.TC.Devs, "mgmt0") || tg.TreeOf("mgmt0") == nil {
		t.Fatalf("the tree is on %v, not on the management interface of the management forward", tg.TC.Devs)
	}
	if !slices.Contains(tg.DupDevs, "mgmt0") {
		t.Errorf("the duplication hook is on %v, not on the management interface", tg.DupDevs)
	}
	strip := func(dev string) string {
		var out []string
		for _, l := range tg.TC.Lines(dev) {
			out = append(out, strings.ReplaceAll(l, " dev "+dev+" ", " dev X "))
		}
		return strings.Join(out, "\n")
	}
	if strip("mgmt0") != strip("wan0") {
		t.Errorf("the management interface's tree differs from the uplink's:\n%s\nuplink:\n%s", strip("mgmt0"), strip("wan0"))
	}
	// the device's answer leaves through the management interface with the mark of its upload class
	e := newEval(t, tg)
	conn := forwarded("tcp", peerMgmt, entryMgmt, 8443)
	e.send(conn, "original", "mgmt0", 0)
	reply := e.send(conn, "reply", "br-iot", 0)
	f := faultOf(t, tg, w.overlays[0].Id.String(), "")
	found := false
	for _, c := range tg.TreeOf("mgmt0").Classes {
		if c.Mark == reply.Mark&MarkMask && c.ID == f.ID && c.Dir == Upload {
			found = true
		}
	}
	if !found {
		t.Errorf("the device's answer (mark 0x%08x) has no upload class of the fault %d on mgmt0", reply.Mark, f.ID)
	}

	for name, mod := range map[string]func(*faultWorld){
		"without a management forward": func(w *faultWorld) {
			fs := *w.cfg.PortForwards
			delete(fs, fwdMgmt)
		},
		"with the management forward disabled": func(w *faultWorld) {
			fs := *w.cfg.PortForwards
			f := fs[fwdMgmt]
			f.Enabled = ptr(false)
			fs[fwdMgmt] = f
		},
	} {
		w := forwardWorld(t)
		mod(w)
		w.overlay(`{target: {device: esp32-43}, fault: {latency: 100ms, duplicate: 1%}}`, 0)
		tg := w.compile(nil)
		if tg.HasErrors() {
			t.Fatalf("%s: problems: %+v", name, tg.Problems)
		}
		// (TCCandidates may name it all the same, so the apply takes away a tree a management forward left there)
		if slices.Contains(tg.TC.Devs, "mgmt0") || slices.Contains(tg.DupDevs, "mgmt0") || tg.TreeOf("mgmt0") != nil {
			t.Errorf("%s: the management interface is among the tc interfaces %v (duplication %v)", name, tg.TC.Devs, tg.DupDevs)
		}
	}
}

// An MTU fault in icmp mode works for the forwarded connections of both entry sides: the device's answers carry
// the PMTU mark and take a route with the fault's MTU out through the entry interface, also on the management
// side, whose answers the rule of table 101 (priority 925) routes before the PMTU mirrors (950). What the peer
// sends to the device takes a route with the MTU into the test network.
func TestAnICMPMTUFaultReachesTheForwardedConnectionsOfBothEntrySides(t *testing.T) {
	w := forwardWorld(t)
	w.overlay(`{target: {group: sensors}, fault: {family: mtu, mtu: {size: 1300, mode: icmp}}}`, 0)
	tg := w.compile(nil)
	if tg.HasErrors() {
		t.Fatalf("problems: %+v", tg.Problems)
	}
	e := newEval(t, tg)
	for _, c := range []struct {
		name, peer, entry string
		port              int
		target, out       string
	}{
		{"uplink", peerUplink, entryUp, 8080, "10.10.0.42", "wan0"},
		{"management", peerMgmt, entryMgmt, 8443, "10.10.0.43", "mgmt0"},
	} {
		conn := forwarded("tcp", c.peer, c.entry, c.port)
		in := e.send(conn, "original", entryIf(c.entry), 0)
		if in.PMTUIndex() == 0 {
			t.Errorf("%s: the peer's packet has no PMTU mark (0x%08x)", c.name, in.Mark)
		}
		if r, ok := routeOf(tg, in.Mark, entryIf(c.entry), netip.MustParseAddr(c.peer), netip.MustParseAddr(c.target)); !ok || r.MTU != 1300 || r.Dev != "br-iot" {
			t.Errorf("%s: the peer's packet to the device takes %+v (decided %v), want a route with MTU 1300 into br-iot", c.name, r, ok)
		}
		reply := e.send(conn, "reply", "br-iot", 0)
		if reply.PMTUIndex() == 0 {
			t.Errorf("%s: the device's answer has no PMTU mark (0x%08x)", c.name, reply.Mark)
		}
		r, ok := routeOf(tg, reply.Mark, "br-iot", netip.MustParseAddr(c.target), netip.MustParseAddr(c.peer))
		if !ok || r.MTU != 1300 || r.Dev != c.out || r.Type == "prohibit" {
			t.Errorf("%s: the device's answer takes %+v (decided %v), want a route with MTU 1300 out through %s", c.name, r, ok, c.out)
		}
	}
	// without the fault the answers of the management side still go back through the management interface
	w = forwardWorld(t)
	tg = w.compile(nil)
	e = newEval(t, tg)
	conn := forwarded("tcp", peerMgmt, entryMgmt, 8443)
	e.send(conn, "original", "mgmt0", 0)
	reply := e.send(conn, "reply", "br-iot", 0)
	if r, ok := routeOf(tg, reply.Mark, "br-iot", netip.MustParseAddr("10.10.0.43"), netip.MustParseAddr(peerMgmt)); !ok || r.Dev != "mgmt0" || r.MTU != 0 {
		t.Errorf("without a fault the management answer takes %+v (decided %v)", r, ok)
	}
}

// A new address of a forward's target device changes the elements of maps only (the engine's element update,
// sameFaultStructure in the apply loop): the classification of the responder uses the per-source elements the
// initiator's uses, and the moved device's forwarded connections get its fault at the new address.
func TestANewAddressOfAForwardTargetChangesOnlyElements(t *testing.T) {
	w := forwardWorld(t)
	dev := w.overlay(`{target: {device: esp32-42}, fault: {latency: 100ms}}`, 0)
	w.overlay(`{target: {network: Lab}, fault: {latency: 50ms, rate: 1Mbit}}`, time.Second)
	w.overlay(`{target: {global: true}, fault: {family: mtu, mtu: {size: 1300, mode: icmp}}}`, 2*time.Second)
	before := w.compile(nil)
	w.setAddrs(map[string][]string{devESP42: {"10.10.0.142"}, devESP43: {"10.10.0.43"}, devLab: {"10.20.0.50"}})
	after := w.compile(nil)
	if after.HasErrors() {
		t.Fatalf("problems: %+v", after.Problems)
	}
	if !sameButMapElements(before, after) {
		a, _ := json.Marshal(before.Nft.Chains)
		b, _ := json.Marshal(after.Nft.Chains)
		t.Errorf("a target's new address changes more than the elements of maps:\n%s", diffLines(string(a), string(b)))
	}
	a, _ := json.Marshal([]any{before.TC, before.Routes, before.Rules})
	b, _ := json.Marshal([]any{after.TC, after.Routes, after.Rules})
	if string(a) != string(b) {
		t.Errorf("a target's new address changes tc or the routing:\n%s", diffLines(string(a), string(b)))
	}
	e := newEval(t, after)
	conn := forwarded("tcp", peerUplink, entryUp, 8080)
	o := e.send(conn, "original", "wan0", 0)
	if conn.replySrc.String() != "10.10.0.142" {
		t.Fatalf("the forward sends to %s", conn.replySrc)
	}
	if f := faultOf(t, after, dev.Id.String(), ""); o.ID() != f.ID || !o.Download() {
		t.Errorf("the moved device's forwarded connection: 0x%08x, want 0x%08x", o.Mark, MarkOf(f.ID, Download))
	}
}

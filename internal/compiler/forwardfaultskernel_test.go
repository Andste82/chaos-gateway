//go:build testbed

package compiler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/linux"
)

// This file runs the classification of forwarded connections (M35b, D43) on the real kernel, on the bed of the
// forwards (forwardkernel_test.go): the device esp32-42 (10.10.0.42) behind br-iot, the server (203.0.113.10)
// behind the uplink wan0 (203.0.113.1). The bed applies the ruleset only (no tc, no policy routing), so the
// marks are read where tc and the routing would read them: a table of the test's own counts the packets of the
// server's connections by their mark in a chain of the prerouting hook after every chain of the gateway's
// (priority 10, the routing decision follows the hook). The engine's testbed test
// (TestADeviceFaultImpairsAForwardedConnectionInBothDirections) measures the delay itself.

// sinkScript receives on udp 5454 and never answers: a forwarded datagram that is the whole connection.
const sinkScript = `
import socket
u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.bind(("0.0.0.0", 5454))
while True:
    u.recvfrom(100)
`

// markProbe is the test's own table: counters of the packets of the connections from src by the fault mark
// (id and direction, MarkMask) they leave the prerouting hook with; "first" counts the first packet of a
// connection (ct state new) with the download mark, and "anyup" every packet with the upload mark, of any
// connection: a global fault also marks the late packets of the connections an earlier case made (the echo
// server of the device closes a connection only when Python collects its socket).
func markProbe(src string, up, down uint32) string {
	return fmt.Sprintf(`table inet m35b {
	counter first {}
	counter down {}
	counter up {}
	counter other {}
	counter anyup {}
	chain probe {
		type filter hook prerouting priority 10; policy accept;
		meta mark & 0x%[4]x == 0x%[2]x counter name "anyup"
		ct original ip saddr %[1]s ct state new meta mark & 0x%[4]x == 0x%[3]x counter name "first"
		ct original ip saddr %[1]s meta mark & 0x%[4]x == 0x%[3]x counter name "down" accept
		ct original ip saddr %[1]s meta mark & 0x%[4]x == 0x%[2]x counter name "up" accept
		ct original ip saddr %[1]s counter name "other"
	}
}
`, src, up, down, MarkMask)
}

// probe installs the test's table anew (its counters at zero).
func (b *accessBed) probe(src string, up, down uint32) {
	b.t.Helper()
	_, _ = b.gw.Run(context.Background(), "nft", "delete", "table", "inet", "m35b")
	b.gw.MustStdin(markProbe(src, up, down), "nft", "-f", "-")
}

// probeCounter reads a counter of the test's table.
func (b *accessBed) probeCounter(name string) int {
	b.t.Helper()
	out := b.gw.Must("nft", "-j", "list", "counter", "inet", "m35b", name)
	var doc struct {
		Nftables []struct {
			Counter *struct {
				Packets int `json:"packets"`
			} `json:"counter"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		b.t.Fatal(err)
	}
	for _, o := range doc.Nftables {
		if o.Counter != nil {
			return o.Counter.Packets
		}
	}
	b.t.Fatalf("no counter %s", name)
	return 0
}

// applyWith is apply with the input changed (a service namespace).
func (b *accessBed) applyWith(mod func(*Input)) *Target {
	b.t.Helper()
	tg := b.w.compile(mod)
	if tg.HasErrors() {
		b.t.Fatalf("problems: %+v", tg.Problems)
	}
	tx, err := tg.Nft.Transaction(b.current)
	if err != nil {
		b.t.Fatal(err)
	}
	b.gw.MustStdin(string(tx), "nft", "-j", "-f", "-")
	out := b.gw.Must("nft", "-j", "list", "ruleset")
	if b.current, err = linux.ParseNft([]byte(out)); err != nil {
		b.t.Fatal(err)
	}
	return tg
}

// settled reads two counters of the gateway and the counter anyup of the test's table once they keep still for
// 500 ms (up to 10 s), one right after the other: the late packets of an earlier case are counted by then.
func (b *accessBed) settled(x, y string) (int, int, int) {
	b.t.Helper()
	read := func() [3]int { return [3]int{b.counter(x), b.counter(y), b.probeCounter("anyup")} }
	v := read()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); {
		time.Sleep(500 * time.Millisecond)
		n := read()
		if n == v {
			break
		}
		v = n
	}
	return v[0], v[1], v[2]
}

// sendDatagram sends one UDP datagram from ns and expects no answer.
func sendDatagram(t *testing.T, b *accessBed, from string, ip string, port int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ns := b.srv
	if from == "dev" {
		ns = b.dev
	}
	if out, err := ns.Run(ctx, "python3", "-c", fmt.Sprintf(`import socket; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.sendto(b"x", (%q, %d))`, ip, port)); err != nil {
		t.Fatalf("send from %s: %v %s", ns.Short, err, out)
	}
	time.Sleep(300 * time.Millisecond)
}

// A device fault and a global fault mark a forwarded connection from its first packet: a single UDP datagram
// through the forward (the whole connection) leaves the prerouting hook with the fault's download mark and is
// counted by the fault's download counter; a TCP connection through the forward has the download mark on what
// the server sends and the upload mark on what the device answers, and no packet of it goes unmarked.
func TestAFaultOfTheTargetMarksAForwardedConnectionFromItsFirstPacketOnTheRealKernel(t *testing.T) {
	b := newForwardBed(t)
	b.dev.Start("python3", "-c", sinkScript)
	b.w.addForward(fwdAddr, `{name: sink, protocol: udp, entry: uplink, external_port: 5454, target: {device: esp32-42}}`)
	b.w.addForward(fwdWeb, `{name: web, protocol: tcp, entry: uplink, external_port: 8080, target: {device: esp32-42}, target_port: 8883}`)
	for _, scope := range []string{`{device: esp32-42}`, `{global: true}`} {
		t.Run(scope, func(t *testing.T) {
			b.w.overlays = nil
			o := b.w.overlay(`{target: `+scope+`, fault: {latency: 100ms}}`, 0)
			tg := b.apply()
			f := faultOf(t, tg, o.Id.String(), "")
			b.probe("203.0.113.10", MarkOf(f.ID, Upload), MarkOf(f.ID, Download))
			downBefore, upBefore, strayBefore := b.settled(f.CounterDown, f.CounterUp)

			sendDatagram(t, b, "srv", "203.0.113.1", 5454)
			if n := b.probeCounter("first"); n != 1 {
				t.Errorf("the first packet of the forwarded datagram has the download mark %d times, want 1 (other marks: %d)", n, b.probeCounter("other"))
			}
			// what else the fault counted as upload meanwhile has the upload mark: the datagram is not among it
			if d, u, stray := b.counter(f.CounterDown)-downBefore, b.counter(f.CounterUp)-upBefore, b.probeCounter("anyup")-strayBefore; d != 1 || u != stray {
				t.Errorf("the fault counted the forwarded datagram %d times as download and %d as upload, want 1 and %d (the other packets with the upload mark)", d, u, stray)
			}

			b.probe("203.0.113.10", MarkOf(f.ID, Upload), MarkOf(f.ID, Download))
			b.expect(b.srv, "tcp", "203.0.113.1", 8080, "ok")
			down, up, other := b.probeCounter("down"), b.probeCounter("up"), b.probeCounter("other")
			if down == 0 || up == 0 || other != 0 || b.probeCounter("first") != 1 {
				t.Errorf("the forwarded TCP connection: %d packets with the download mark (first %d), %d with the upload mark, %d otherwise", down, b.probeCounter("first"), up, other)
			}
		})
	}
}

// sendSYN opens a TCP connection from the device and gives up after half a second, before the first
// retransmission: the connection's first packet, the SYN, is the one packet of it that crosses the prerouting
// hook from the device (what answers it, a reset or nothing, does not come from the device).
func sendSYN(t *testing.T, b *accessBed, ip string, port int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := fmt.Sprintf(`import socket
s = socket.socket(); s.settimeout(0.5)
try:
    s.connect((%q, %d))
except OSError:
    pass`, ip, port)
	if out, err := b.dev.Run(ctx, "python3", "-c", script); err != nil {
		t.Fatalf("connect from %s: %v %s", b.dev.Short, err, out)
	}
	time.Sleep(300 * time.Millisecond)
}

// The redirects of the service namespace are DNATs too, and keep their classification as the initiator's with a
// forward in the ruleset: the device's DNS query to the gateway (the service redirect), its NTP query to a
// server behind the uplink (the redirect of its time fault) and its TLS connection to a server behind the
// uplink (the TLS redirect of its TLS case) leave the hook with the device's upload mark and are counted once,
// by the device's fault. The bed has no service namespace; its address lies on a dummy interface
// svc0 of the gateway, which is enough for the prerouting hook (the packets go nowhere after it).
func TestTheRedirectsKeepTheirClassificationWithAForwardOnTheRealKernel(t *testing.T) {
	b := newForwardBed(t)
	b.gw.Must("ip", "link", "add", ServiceHostIf, "type", "dummy")
	b.gw.Must("ip", "addr", "add", ServiceHostCIDR.String(), "dev", ServiceHostIf)
	b.gw.Must("ip", "link", "set", ServiceHostIf, "up")
	b.w.addForward(fwdWeb, `{name: web, protocol: tcp, entry: uplink, external_port: 8080, target: {device: esp32-42}, target_port: 8883}`)
	o := b.w.overlay(`{target: {device: esp32-42}, fault: {latency: 100ms}}`, 0)
	b.w.overlay(`{target: {device: esp32-42}, time: {offset: 1h}}`, time.Second)
	b.w.overlay(`{target: {device: esp32-42}, tls: {case: expired}}`, 2*time.Second)
	tg := b.applyWith(func(in *Input) { in.ServiceNS = ServiceNSDefault })
	if len(tg.TLSCases) == 0 {
		t.Fatalf("the TLS case is not compiled: %+v", tg.Problems)
	}
	f := faultOf(t, tg, o.Id.String(), "")
	for _, c := range []struct {
		name string
		tcp  bool
		ip   string
		port int
	}{{"DNS to the gateway", false, "10.10.0.1", 53}, {"NTP behind the uplink", false, "203.0.113.10", 123}, {"TLS behind the uplink", true, "203.0.113.10", 443}} {
		b.probe("10.10.0.42", MarkOf(f.ID, Upload), MarkOf(f.ID, Download))
		up := b.counter(f.CounterUp)
		if c.tcp {
			sendSYN(t, b, c.ip, c.port)
		} else {
			sendDatagram(t, b, "dev", c.ip, c.port)
		}
		// what answers the device has the download mark, as an answer of the device's own connection has: the bed
		// applies the ruleset without the routes of the service namespace, so the SYN of the TLS redirect reaches the
		// server, which resets it; a first packet the responder classification took would be counted by "first"
		if n := b.probeCounter("up"); n != 1 || b.probeCounter("first") != 0 || b.probeCounter("other") != 0 {
			t.Errorf("%s: %d packets with the device's upload mark, %d first packets with the download mark (%d with it in all), %d otherwise; want the one first packet as upload",
				c.name, n, b.probeCounter("first"), b.probeCounter("down"), b.probeCounter("other"))
		}
		if d := b.counter(f.CounterUp) - up; d != 1 {
			t.Errorf("%s: the device's fault counted the first packet %d times, want once", c.name, d)
		}
	}
	// the device's own connection to the server stays the initiator's too
	b.probe("10.10.0.42", MarkOf(f.ID, Upload), MarkOf(f.ID, Download))
	b.expect(b.dev, "tcp", "203.0.113.10", 8883, "ok")
	if b.probeCounter("up") == 0 || b.probeCounter("down") == 0 || b.probeCounter("other") != 0 {
		t.Errorf("the device's own connection: up %d, down %d, other %d", b.probeCounter("up"), b.probeCounter("down"), b.probeCounter("other"))
	}
	if !strings.Contains(b.gw.Must("nft", "list", "table", "inet", "chaosgw"), "dnat") {
		t.Fatal("the ruleset has no DNAT: the test proves nothing")
	}
}

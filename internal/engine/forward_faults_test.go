package engine_test

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/compiler"
	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/linux"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// Faults on forwarded connections (M35b, D43) in the engine: explain resolves a forwarded connection with the
// forward's target as responder and names the winners and the kernel's marks as for any connection of the
// device; a new address of the target stays an element update with its faults in force.

var tester = model.Owner{Type: "user", Id: "test"}

// forwardedLab is the harness with the forward tcp/8080 on the uplink to esp32-42:80, the device at 10.10.0.31.
func forwardedLab(t *testing.T) *harness {
	t.Helper()
	h, _ := dhcpHarness(t)
	h.mustApply(h.revision(withForwardToDevice))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg)})
	h.observe()
	h.barrier()
	return h
}

// explainForwarded explains a connection from peer to the uplink's address (203.0.113.1) on the port.
func (h *harness) explainForwarded(peer string, port int) *engine.Explanation {
	h.t.Helper()
	return h.explain(engine.ExplainQuery{Src: netip.MustParseAddr(peer), Dst: "203.0.113.1", Protocol: "tcp", Port: port})
}

func familyOf(ex *engine.Explanation, family string) *engine.ExplainFamily {
	for i := range ex.Faults {
		if ex.Faults[i].Family == family {
			return &ex.Faults[i]
		}
	}
	return nil
}

// Explain of a forwarded connection lists the faults of the target as for any connection of the device: the
// winner of the impairment family with what it overrode, the mtu winner, no DNS fault (a family that does not
// apply to a forwarded connection), the fault id with the marks of the device's upload and download and the
// PMTU table; the forward, its rule decision and its status stay, without the note that faults do not apply.
func TestExplainListsTheFaultsOfAForwardedConnectionWithTheMarksOfTheDevice(t *testing.T) {
	h := forwardedLab(t)
	dev := h.mustPut(tester, "target: {device: "+devID+"}\nfault: {latency: 100ms}").Overlay
	net := h.mustPut(tester, "target: {network: "+iotID+"}\nfault: {latency: 50ms}").Overlay
	mtu := h.mustPut(tester, "target: {device: "+devID+"}\nfault: {family: mtu, mtu: {size: 1300, mode: icmp}}").Overlay
	h.mustPut(tester, "target: {device: "+devID+"}\ndns: {action: nxdomain}")
	h.barrier()

	ex := h.explainForwarded("198.51.100.7", 8080)
	if ex.Forward == nil || ex.Forward.ID != fwdID || ex.Forward.TargetIP != "10.10.0.31" || ex.Forward.Port != 80 {
		t.Fatalf("forward %+v", ex.Forward)
	}
	if strings.Contains(ex.Forward.Note, "do not apply") || strings.Contains(ex.Forward.Note, domainFaultsNotOnForwardsText) {
		t.Errorf("the forward still says %q", ex.Forward.Note)
	}
	if ex.Access.Verdict != "allow" || ex.Access.Layer != domain.AccessPortForward {
		t.Errorf("access %+v", ex.Access)
	}
	imp := familyOf(ex, domain.FamilyImpairment)
	if imp == nil || imp.Winner == nil || imp.Winner.Id.String() != dev.Id.String() {
		t.Fatalf("the impairment family of the forwarded connection: %+v (faults %+v)", imp, ex.Faults)
	}
	lost := false
	for _, o := range imp.Overridden {
		lost = lost || o.Id.String() == net.Id.String()
	}
	if !lost {
		t.Errorf("the network fault is not among the overridden: %+v", imp.Overridden)
	}
	if m := familyOf(ex, domain.FamilyMTU); m == nil || m.Winner == nil || m.Winner.Id.String() != mtu.Id.String() {
		t.Errorf("the mtu family: %+v", m)
	}
	for _, fam := range []string{domain.FamilyDNS, domain.FamilyTLS, domain.FamilyTime, domain.FamilyDHCP, domain.FamilyTunnel} {
		if f := familyOf(ex, fam); f != nil {
			t.Errorf("the family %s is listed for a forwarded connection: %+v", fam, f)
		}
	}

	// the kernel: the fault id of the device's fault, the marks of the device's two directions, the PMTU table
	s := h.e.Snapshot()
	var id int
	for _, f := range s.Faults {
		if f.Source == dev.Id.String() {
			id = f.ID
		}
	}
	if id == 0 {
		t.Fatalf("the device's fault has no id: %+v", s.Faults)
	}
	want := engine.ExplainKernel{FaultID: id, MarkUpload: fmt.Sprintf("0x%08x", compiler.MarkOf(id, compiler.Upload)),
		MarkDownload: fmt.Sprintf("0x%08x", compiler.MarkOf(id, compiler.Download))}
	k := ex.Kernel
	if k == nil || k.FaultID != want.FaultID || k.MarkUpload != want.MarkUpload || k.MarkDownload != want.MarkDownload || k.PMTUTable == 0 {
		t.Fatalf("kernel %+v, want %+v and a PMTU table", k, want)
	}
	// the device's own connection has the same id and marks: upload is what the device sends either way
	own := h.explain(engine.ExplainQuery{Device: devID, Dst: "198.51.100.7", Protocol: "tcp", Port: 443})
	if own.Kernel == nil || own.Kernel.FaultID != k.FaultID || own.Kernel.MarkUpload != k.MarkUpload || own.Kernel.MarkDownload != k.MarkDownload || own.Kernel.PMTUTable != k.PMTUTable {
		t.Errorf("the device's own connection: %+v, the forwarded one %+v", own.Kernel, k)
	}
}

// domainFaultsNotOnForwardsText is the note of M35a that M35b drops.
const domainFaultsNotOnForwardsText = "faults do not apply to forwarded connections"

// The selectors of a fault are matched in the responder form: its ports against the target port (80), not the
// external one (8080); its destination against the peer; a destination `uplink` does not match a peer of the
// management network.
func TestExplainMatchesTheSelectorsOfAFaultInTheResponderFormForAForwardedConnection(t *testing.T) {
	h := forwardedLab(t)
	external := h.mustPut(tester, "target: {device: "+devID+"}\nfault: {protocol: tcp, ports: [8080], latency: 10ms}").Overlay
	target := h.mustPut(tester, "target: {device: "+devID+"}\nfault: {protocol: tcp, ports: [80], destination: {uplink: true}, latency: 20ms}").Overlay
	h.barrier()
	winner := func(ex *engine.Explanation) string {
		if f := familyOf(ex, domain.FamilyImpairment); f != nil && f.Winner != nil {
			return f.Winner.Id.String()
		}
		return ""
	}
	if got := winner(h.explainForwarded("198.51.100.7", 8080)); got != target.Id.String() {
		t.Errorf("a peer behind the uplink: the winner %q, want the fault on the target port %s (not %s)", got, target.Id, external.Id)
	}
	ex := h.explain(engine.ExplainQuery{Src: netip.MustParseAddr("192.168.56.20"), Dst: "203.0.113.1", Protocol: "tcp", Port: 8080})
	if ex.Forward == nil {
		t.Fatalf("not explained as forwarded: %+v", ex)
	}
	if got := winner(ex); got == target.Id.String() || got == external.Id.String() {
		t.Errorf("a peer of the management network: the winner %q, which names the uplink or the external port", got)
	}
}

// A new address of a forward's target with faults in force is an element update (sameFaultStructure): no full
// apply, no tc command, and the forwarded connection is explained with the device's fault at its new address.
func TestANewAddressOfAForwardTargetWithFaultsStaysAnElementUpdate(t *testing.T) {
	h := forwardedLab(t)
	dev := h.mustPut(tester, "target: {device: "+devID+"}\nfault: {latency: 100ms}").Overlay
	h.mustPut(tester, "target: {global: true}\nfault: {family: mtu, mtu: {size: 1300, mode: icmp}}")
	h.barrier()
	gen := h.e.Snapshot().Generation
	before := len(h.k.Commands())
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.77", macCfg)})
	h.observe()
	h.barrier()
	ran := h.k.Commands()[before:]
	for _, c := range ran {
		if strings.HasPrefix(c, "ip -batch") || strings.HasPrefix(c, "ip -j") || strings.HasPrefix(c, "tc ") {
			t.Errorf("the address change took more than an element update: %s\n%s", c, strings.Join(ran, "\n"))
		}
	}
	if got, want := h.forwardElements(), h.e.Snapshot().Forwards[0].Iface+" . tcp . 8080 : 10.10.0.77 . 80"; got != want {
		t.Fatalf("the DNAT map holds %q, want %q", got, want)
	}
	if h.e.Snapshot().Generation == gen {
		t.Fatal("the address change made no generation")
	}
	ex := h.explainForwarded("198.51.100.7", 8080)
	if f := familyOf(ex, domain.FamilyImpairment); ex.Forward == nil || ex.Forward.TargetIP != "10.10.0.77" || f == nil || f.Winner == nil || f.Winner.Id.String() != dev.Id.String() {
		t.Errorf("after the move: forward %+v, faults %+v", ex.Forward, ex.Faults)
	}
}

// A forward from the management side and a fault of its target change nothing the administrator could be
// locked out by: the management interface carries the tc tree of the forward's answers, but a revision that
// adds them is not lockout-relevant.
func TestAManagementForwardWithAFaultIsNotLockoutRelevant(t *testing.T) {
	h := newHarness(t)
	cur := h.clone()
	next := h.clone()
	withForwardToDevice(next)
	f := (*next.PortForwards)[fwdID]
	f.Entry = model.PortForwardEntryManagement
	f.ExternalPort = 8443
	(*next.PortForwards)[fwdID] = f
	next.Faults = &map[string]model.ConfigFault{"f3000000-0000-4000-8000-000000000001": {Name: ptr("slow"),
		Source: &model.Scope{Device: ptr(devID)}, Latency: ptr("100ms")}}
	if engine.LockoutRelevant(cur, next) {
		t.Error("a management forward with a fault of its target needs a confirmation")
	}
}

package engine_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/linux"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// The gateway's own DNS names in the snapshot (issue #166, plan §2.6): the plan follows the devices' addresses with
// every observation, without an apply, and explain answers a name of a zone as the DNS proxy does.

const (
	dnsCamID  = "cccccccc-1111-4111-8111-cccccccccccc"
	dnsCamMAC = "02:00:00:00:00:11"
)

// withDNSNames gives IoT the domain lab.internal and DHCP, and adds the device Kamera_Flur_1 of IoT next to esp32-42,
// which has no network of its own (it is named in the domain of the network it is seen in).
func withDNSNames(c *model.Configuration) {
	withDHCPAndDevice(c)
	n := (*c.Networks)[iotID]
	lan, _ := n.AsLanNetwork()
	domain := "lab.internal"
	lan.Dns = &model.NetworkDns{Domain: &domain}
	_ = n.FromLanNetwork(lan)
	(*c.Networks)[iotID] = n
	network := iotID
	(*c.Devices)[dnsCamID] = model.Device{Name: "Kamera_Flur_1", Network: &network, Identifiers: &model.DeviceIdentifiers{Macs: &[]string{dnsCamMAC}}}
}

// dnsAnswer is what the snapshot's plan answers for a name: the addresses, NXDOMAIN, NODATA or "outside".
func dnsAnswer(s *engine.Snapshot, name string) string {
	zone, addrs, found := s.DNS.Lookup(name)
	switch {
	case zone == nil:
		return "outside"
	case !found:
		return "NXDOMAIN"
	case len(addrs) == 0:
		return "NODATA"
	}
	var out []string
	for _, a := range addrs {
		out = append(out, a.String())
	}
	return strings.Join(out, ",")
}

func TestTheSnapshotCarriesTheDNSPlanOfTheObservedDevices(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustApply(h.revision(withDNSNames))
	// before anything is seen: the gateway's name only
	s := h.e.Snapshot()
	if got := dnsAnswer(s, "gw.lab.internal"); got != "10.10.0.1" {
		t.Errorf("gw.lab.internal = %s", got)
	}
	if got := dnsAnswer(s, "kamera-flur-1.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("a device without an address: %s", got)
	}
	if d, ok := s.DeviceDNS(dnsCamID); !ok || d.Status != model.NoAddress || d.Fqdn == nil || *d.Fqdn != "kamera-flur-1.lab.internal" {
		t.Errorf("the device's name: %+v", d)
	}

	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.11", dnsCamMAC), neighbor("10.10.0.31", macCfg)})
	h.observe()
	s = h.e.Snapshot()
	for name, want := range map[string]string{
		"kamera-flur-1.lab.internal": "10.10.0.11",
		"esp32-42.lab.internal":      "10.10.0.31", // placed by observation: the network it is seen in
		"gw.lab.internal":            "10.10.0.1",
		"unknown.lab.internal":       "NXDOMAIN",
		"example.test":               "outside",
	} {
		if got := dnsAnswer(s, name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	d, ok := s.DeviceDNS(dnsCamID)
	if !ok || d.Status != model.Resolves || d.Address == nil || *d.Address != "10.10.0.11" || !d.Derived || d.Name == nil ||
		*d.Name != "kamera-flur-1" || d.Network == nil || d.Network.String() != iotID {
		t.Errorf("the device's name: %+v", d)
	}
	if esp, ok := s.DeviceDNS(devID); !ok || esp.Status != model.Resolves || esp.Network == nil || esp.Network.String() != iotID {
		t.Errorf("esp32-42: %+v", esp)
	}
	var ptr string
	for _, r := range s.DNS.Reverse {
		if r.Address == netip.MustParseAddr("10.10.0.11") {
			ptr = r.Name
		}
	}
	if ptr != "kamera-flur-1.lab.internal" {
		t.Errorf("the reverse name of 10.10.0.11: %q (%+v)", ptr, s.DNS.Reverse)
	}
}

func TestTheDNSPlanChangesWhenTheDevicesAddressChanges(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustApply(h.revision(withDNSNames))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.11", dnsCamMAC)})
	h.observe()
	if got := dnsAnswer(h.e.Snapshot(), "kamera-flur-1.lab.internal"); got != "10.10.0.11" {
		t.Fatalf("before: %s", got)
	}
	rev := h.e.Snapshot().Revision
	// the device moves to another address: the next observation names it there, without an apply
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.21", dnsCamMAC)})
	h.observe()
	s := h.e.Snapshot()
	if got := dnsAnswer(s, "kamera-flur-1.lab.internal"); got != "10.10.0.21" {
		t.Errorf("after the move: %s", got)
	}
	if s.Revision != rev {
		t.Errorf("the revision changed from %d to %d", rev, s.Revision)
	}
	ptr := ""
	for _, r := range s.DNS.Reverse {
		switch r.Address {
		case netip.MustParseAddr("10.10.0.11"):
			t.Errorf("the old address keeps its reverse name: %+v", r)
		case netip.MustParseAddr("10.10.0.21"):
			ptr = r.Name
		}
	}
	if ptr != "kamera-flur-1.lab.internal" {
		t.Errorf("the reverse name of the new address: %q (%+v)", ptr, s.DNS.Reverse)
	}
}

// A configured device without a network is named in the network of its most current address. One that moves to
// another network is named there with the observation that sees it there, although the entry of its old address
// lingers STALE (a configured device keeps it as a yielding claim, and the kernel keeps it for good on a quiet network):
// the device's state may still place it in the old network by the order of its addresses, the name follows the device.
func TestTheNameFollowsADeviceWithoutANetworkToItsNewNetwork(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustApply(h.revision(func(c *model.Configuration) {
		withDNSNames(c)
		n := (*c.Networks)[labNetID]
		lan, _ := n.AsLanNetwork()
		d := "office.internal"
		lan.Dns = &model.NetworkDns{Domain: &d}
		_ = n.FromLanNetwork(lan)
		(*c.Networks)[labNetID] = n
	}))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg)})
	h.observe()
	s := h.e.Snapshot()
	if got := dnsAnswer(s, "esp32-42.lab.internal"); got != "10.10.0.31" {
		t.Fatalf("before the move: esp32-42.lab.internal = %s", got)
	}

	moved := neighbor("10.20.0.5", macCfg)
	moved.Dev = "br-lab"
	h.k.SetNeighbors([]linux.Neighbor{staleNeighbor("10.10.0.31", macCfg), moved})
	h.observe()
	h.observe()
	s = h.e.Snapshot()
	if cur := s.Identity.Current[devID]; len(cur) != 2 || cur[0] != netip.MustParseAddr("10.20.0.5") {
		t.Fatalf("the test needs the new address first and the old one lingering: %v", cur)
	}
	if got := dnsAnswer(s, "esp32-42.office.internal"); got != "10.20.0.5" {
		t.Errorf("after the move: esp32-42.office.internal = %s, want the new address", got)
	}
	if got := dnsAnswer(s, "esp32-42.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("after the move: esp32-42.lab.internal = %s, want NXDOMAIN (the old address lingers only)", got)
	}
	if d, ok := s.DeviceDNS(devID); !ok || d.Network == nil || d.Network.String() != labNetID || d.Status != model.Resolves {
		t.Errorf("the device's name: %+v", d)
	}
}

// A snapshot that goes out for something else (an overlay) keeps the plan as it is: it is worked out again only for a
// new configuration or a new observation.
func TestASnapshotWithoutNewInputsKeepsTheDNSPlan(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustApply(h.revision(withDNSNames))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.11", dnsCamMAC)})
	h.observe()
	before := h.e.Snapshot()
	if len(before.DNS.Zones) != 1 {
		t.Fatalf("zones %+v", before.DNS.Zones)
	}
	h.mustPut(alice, iotLatency)
	after := h.barrier()
	if after.Generation == before.Generation || len(after.Overlays) != 1 {
		t.Fatalf("the overlay made no new snapshot: generation %d → %d", before.Generation, after.Generation)
	}
	if &after.DNS.Zones[0] != &before.DNS.Zones[0] {
		t.Error("the plan was worked out again for a snapshot without new inputs")
	}
	// a new observation works it out again, to the same content
	h.observe()
	again := h.e.Snapshot()
	if &again.DNS.Zones[0] == &before.DNS.Zones[0] {
		t.Error("an observation did not work the plan out again")
	}
	if dnsAnswer(again, "kamera-flur-1.lab.internal") != "10.10.0.11" || len(again.DNS.Zones[0].Records) != len(before.DNS.Zones[0].Records) {
		t.Errorf("the same observation gives another plan: %+v", again.DNS.Zones)
	}
	// and so does a new configuration: the domain goes, and the zone with it
	h.mustApply(h.revision(func(c *model.Configuration) {
		withDNSNames(c)
		n := (*c.Networks)[iotID]
		lan, _ := n.AsLanNetwork()
		lan.Dns = nil
		_ = n.FromLanNetwork(lan)
		(*c.Networks)[iotID] = n
	}))
	if s := h.e.Snapshot(); len(s.DNS.Zones) != 0 || s.DNS.Devices[dnsCamID].Status != domain.DNSNoDomain {
		t.Errorf("without the domain: %+v", s.DNS)
	}
}

func TestExplainResolvesANameOfAZoneAndNamesTheDevicesAtBothEnds(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustApply(h.revision(withDNSNames))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.11", dnsCamMAC), neighbor("10.10.0.31", macCfg)})
	h.observe()

	ex := h.explain(engine.ExplainQuery{Device: "esp32-42", Dst: "Kamera-Flur-1.lab.internal.", Protocol: "tcp", Port: 554})
	if ex.Source.Device == nil || ex.Source.Device.DNS == nil || ex.Source.Device.DNS.Fqdn == nil || *ex.Source.Device.DNS.Fqdn != "esp32-42.lab.internal" {
		t.Errorf("source %+v", ex.Source.Device)
	}
	d := ex.Destination
	if d == nil || d.Hostname != "Kamera-Flur-1.lab.internal." || d.Resolved == nil || strings.Join(*d.Resolved, ",") != "10.10.0.11" {
		t.Fatalf("destination %+v", d)
	}
	if d.Device == nil || d.Device.ID != dnsCamID || d.Device.Name != "Kamera_Flur_1" || d.Device.DNS == nil || d.Device.DNS.Status != model.Resolves {
		t.Errorf("destination device %+v", d.Device)
	}
	// judged with the address: the route of the kernel and an access decision that is not the "cannot be placed" one
	if ex.Route == nil || strings.Contains(ex.Access.Reason, "cannot be placed") {
		t.Errorf("not judged with the address: access %+v, route %+v", ex.Access, ex.Route)
	}

	// an address of the device as destination names it too
	ex = h.explain(engine.ExplainQuery{Device: "esp32-42", Dst: "10.10.0.11"})
	if ex.Destination == nil || ex.Destination.Device == nil || ex.Destination.Device.ID != dnsCamID || ex.Destination.Resolved != nil {
		t.Errorf("destination %+v", ex.Destination)
	}

	// a name of the zone without a record: no address, and the reason says why
	ex = h.explain(engine.ExplainQuery{Device: "esp32-42", Dst: "unknown.lab.internal"})
	if d := ex.Destination; d == nil || d.Resolved == nil || len(*d.Resolved) != 0 || d.Device != nil {
		t.Errorf("destination %+v", ex.Destination)
	}
	if !strings.Contains(ex.Access.Reason, "NXDOMAIN") || !strings.Contains(ex.Access.Reason, "lab.internal") || ex.Route != nil {
		t.Errorf("access %+v, route %+v", ex.Access, ex.Route)
	}
	ex = h.explain(engine.ExplainQuery{Device: "esp32-42", Dst: "lab.internal"})
	if d := ex.Destination; d == nil || d.Resolved == nil || len(*d.Resolved) != 0 || !strings.Contains(ex.Access.Reason, "NODATA") {
		t.Errorf("the apex: %+v, %+v", ex.Destination, ex.Access)
	}

	// a name outside every zone is not judged, as before
	ex = h.explain(engine.ExplainQuery{Device: "esp32-42", Dst: "example.test"})
	if d := ex.Destination; d == nil || d.Resolved != nil || d.Device != nil || ex.Route != nil {
		t.Errorf("a name outside every zone: %+v", ex.Destination)
	}
}

// While a revision waits for its confirmation, the kernel runs it: the identity is resolved against it and Kea hands out
// its domain, so the DNS plan follows it too, not the committed revision. A rollback takes the plan back with the
// kernel.
func TestTheDNSPlanFollowsARevisionThatWaitsForItsConfirmation(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustApply(h.revision(func(c *model.Configuration) {
		withDNSNames(c)
		n := (*c.Networks)[iotID]
		lan, _ := n.AsLanNetwork()
		lan.Dns = nil
		_ = n.FromLanNetwork(lan)
		(*c.Networks)[iotID] = n
	}))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.11", dnsCamMAC), neighbor("10.10.0.31", macCfg)})
	h.observe()
	if s := h.e.Snapshot(); len(s.DNS.Zones) != 0 {
		t.Fatalf("zones without a domain: %+v", s.DNS.Zones)
	}

	// the pending revision gives IoT the domain: its devices' names resolve at once, as DHCP hands the domain out
	a := h.mustApply(h.revision(func(c *model.Configuration) { withDNSNames(c); lockoutChange(c) }), engine.ApplyOptions{ConfirmTimeout: 30 * time.Second})
	if a.Status != "pending_confirm" {
		t.Fatalf("%+v", a)
	}
	h.observe()
	s := h.e.Snapshot()
	if s.Pending == nil {
		t.Fatal("not pending")
	}
	for name, want := range map[string]string{"gw.lab.internal": "10.10.0.1", "kamera-flur-1.lab.internal": "10.10.0.11"} {
		if got := dnsAnswer(s, name); got != want {
			t.Errorf("pending: %s = %s, want %s", name, got, want)
		}
	}
	if d, ok := s.DeviceDNS(dnsCamID); !ok || d.Status != model.Resolves {
		t.Errorf("pending: the device's name %+v", d)
	}

	// nobody confirms: the domain goes with the rollback
	h.clk.Advance(31 * time.Second)
	s = h.barrier()
	for i := 0; i < 100 && s.Pending != nil; i++ {
		time.Sleep(10 * time.Millisecond)
		s = h.barrier()
	}
	if s.Pending != nil {
		t.Fatalf("not rolled back: %+v", s.Pending)
	}
	if len(s.DNS.Zones) != 0 || dnsAnswer(s, "kamera-flur-1.lab.internal") != "outside" {
		t.Errorf("after the rollback: %+v", s.DNS.Zones)
	}
}

// A static entry with several addresses is answered in the order it lists them, and the device connects to the first
// one: explain judges the traffic with that address, not the lowest one, or an access rule that treats the addresses
// differently would get another verdict in explain than on the wire.
func TestExplainJudgesANameWithTheFirstAddressTheProxyAnswers(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.mustApply(h.revision(func(c *model.Configuration) {
		withDNSNames(c)
		n := (*c.Networks)[iotID]
		lan, _ := n.AsLanNetwork()
		lan.Dns.StaticEntries = &[]model.DnsStaticEntry{{Name: "nas.lab.internal", Addresses: []string{"10.10.0.11", "10.10.0.2"}}}
		_ = n.FromLanNetwork(lan)
		(*c.Networks)[iotID] = n
	}))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.11", dnsCamMAC), neighbor("10.10.0.31", macCfg)})
	h.observe()
	if got := dnsAnswer(h.e.Snapshot(), "nas.lab.internal"); got != "10.10.0.11,10.10.0.2" {
		t.Fatalf("the proxy's answer: %s", got)
	}

	ex := h.explain(engine.ExplainQuery{Device: "esp32-42", Dst: "nas.lab.internal", Protocol: "tcp", Port: 445})
	d := ex.Destination
	if d == nil || d.Resolved == nil || strings.Join(*d.Resolved, ",") != "10.10.0.11,10.10.0.2" {
		t.Fatalf("destination %+v", d)
	}
	// 10.10.0.11 is the camera's: judged with 10.10.0.2 (the lowest) it would name no device
	if d.Device == nil || d.Device.ID != dnsCamID {
		t.Errorf("not judged with the first address of the answer: device %+v", d.Device)
	}
}

// A read of the DHCP leases that fails (Kea's control socket not up yet after a start, Kea restarting, a page that timed
// out) is not "no leases": a quiet device known only by its lease keeps its address and its name with the leases of the
// last read that worked, instead of losing both for an observation and getting them back with the next, each time with
// a new generation of the DNS proxy's configuration and NXDOMAIN cached by the clients meanwhile. An observation before
// any read worked does not count as one that knows the devices, so the DNS proxy's configuration keeps holding the
// names back after a start (api/dns.go).
func TestAFailedReadOfTheLeasesKeepsTheNamesOfTheDevicesKnownByTheirLease(t *testing.T) {
	h, f := dhcpHarness(t)
	h.mustApply(h.revision(withDNSNames))
	sid := 0
	for id := range h.e.Snapshot().KeaNetworks {
		sid = id
	}
	if n := h.e.Snapshot().Observations; n != 0 {
		t.Fatalf("the test needs an engine without an observation: %d", n)
	}
	f.setLeases(lease("10.10.0.150", dnsCamMAC, sid))
	f.setLeasesErr(errors.New("kea: connection refused"))
	h.observe()
	s := h.e.Snapshot()
	if s.Observations != 0 {
		t.Errorf("an observation without the leases counts as one that knows the devices: %d", s.Observations)
	}
	if got := dnsAnswer(s, "kamera-flur-1.lab.internal"); got != "NXDOMAIN" {
		t.Errorf("before any read of the leases: %s", got)
	}

	f.setLeasesErr(nil)
	h.observe()
	s = h.e.Snapshot()
	if got := dnsAnswer(s, "kamera-flur-1.lab.internal"); got != "10.10.0.150" || s.Observations != 1 {
		t.Fatalf("with the lease: %s, %d observations", got, s.Observations)
	}

	f.setLeasesErr(errors.New("kea: lease4-get-page timed out"))
	h.observe()
	s = h.e.Snapshot()
	if got := dnsAnswer(s, "kamera-flur-1.lab.internal"); got != "10.10.0.150" {
		t.Errorf("after a failed read: %s, want the address of the last lease read", got)
	}
	if s.Observations != 2 || len(s.Leases) != 1 || s.Leases[0].Ip != "10.10.0.150" {
		t.Errorf("after a failed read: %d observations, leases %+v", s.Observations, s.Leases)
	}
	if d := h.device(dnsCamID); d == nil || len(d.Addresses) != 1 || d.Addresses[0].String() != "10.10.0.150" {
		t.Errorf("the device after a failed read: %+v", d)
	}
}

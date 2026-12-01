//go:build testbed

package engine_test

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/testbed"
)

// The DHCP half of the gateway's own DNS names (issue #166, plan §2.6) on the real kernel: the real Kea hands out the network's
// dns.domain as option 15 when the network names none, and the DNS plan of the snapshot (what the DNS proxy's zone is made of) follows
// the device's lease to a new address within one observation. The proxy's half (a client resolves the name, the short name through
// the search list) is the API's level 1 test TestAClientResolvesADeviceNameOfAnyNetworkOnTheRealKernel: no bed runs Kea and the
// proxy together.

const namesCamID = "cccccccc-3333-4333-8333-cccccccccccc"

// withLabDomain gives IoT the domain lab.internal (and no option 15 of its own) and configures the device Kamera_Flur_1 with the MAC
// of client A, in IoT, without a fixed address.
func withLabDomain(c *model.Configuration) {
	n := (*c.Networks)[tIoT]
	lan, _ := n.AsLanNetwork()
	domainName := "lab.internal"
	lan.Dns = &model.NetworkDns{Domain: &domainName}
	_ = n.FromLanNetwork(lan)
	(*c.Networks)[tIoT] = n
	macs := []string{testbed.ClientAMAC}
	c.Devices = &map[string]model.Device{
		namesCamID: {Name: "Kamera_Flur_1", Network: ptrS(tIoT), Identifiers: &model.DeviceIdentifiers{Macs: &macs}},
	}
}

// activeKeaLease is the address of a lease in the default state (0) that Kea holds for a MAC address, empty without one.
func (b *dhcpBed) activeKeaLease(mac string) string {
	b.t.Helper()
	ls, err := b.kc.Leases(context.Background())
	if err != nil {
		b.t.Fatal(err)
	}
	for _, l := range ls {
		if strings.EqualFold(l.MAC, mac) && l.State == 0 {
			return l.IP
		}
	}
	return ""
}

// planAddr is the address the snapshot's DNS plan has for kamera-flur-1.lab.internal, empty without a record.
func (b *dhcpBed) planAddr() string {
	_, addrs, found := b.e.Snapshot().DNS.Lookup("kamera-flur-1.lab.internal")
	if !found || len(addrs) == 0 {
		return ""
	}
	return addrs[0].String()
}

func (b *dhcpBed) waitPlanAddr(want string, d time.Duration) {
	b.t.Helper()
	deadline := time.Now().Add(d)
	for b.planAddr() != want {
		if time.Now().After(deadline) {
			dev := b.e.Snapshot().DNS.Devices[namesCamID]
			b.t.Fatalf("the DNS plan has %q for kamera-flur-1.lab.internal after %v, want %s (device: %+v)", b.planAddr(), d, want, dev)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// #166: a network with dns.domain and no option 15: udhcpc gets the domain as its search domain from the real Kea, the device's name
// resolves in the DNS plan to its lease, and when the device gives the lease back and takes another address, the plan has the new one
// within one observation (the poller reads every 200 ms here, every second in the product), without an apply.
func TestTheNetworkDomainIsTheSearchDomainAndTheNameFollowsTheLeaseOnTheRealKernel(t *testing.T) {
	b := newDHCPBed(t)
	b.apply(func(c *model.Configuration) {
		dhcpOn(c)
		withLabDomain(c)
	})
	b.follow()
	const first, second = "10.10.0.150", "10.10.0.151" // in the default pool, the second half of the /24

	log, client := b.udhcpcProcess(b.top.A, 8, "-r", first)
	line, ok := waitLine(t, log, "bound", 1, 30*time.Second)
	if !ok {
		t.Fatalf("the client got no lease: %q", clientLines(log))
	}
	if got := field(line, "ip"); got != first {
		t.Fatalf("the client got %s, want the address it asked for, %s", got, first)
	}
	if got := field(line, "domain"); got != "lab.internal" {
		t.Errorf("option 15 is %q, want the network's dns.domain lab.internal: %q", got, line)
	}
	b.waitPlanAddr(first, 5*time.Second)
	if dev := b.e.Snapshot().DNS.Devices[namesCamID]; dev.Status != domain.DNSResolves || dev.FQDN != "kamera-flur-1.lab.internal" || !dev.Derived {
		t.Errorf("the device's DNS name: %+v", dev)
	}
	rev := b.st.ActiveID()

	// the device gives its lease back (SIGUSR2: udhcpc sends a DHCPRELEASE and deconfigures) and asks for another address
	if err := syscall.Kill(client.Pid(), syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}
	if _, ok := waitLine(t, log, "deconfig", 2, 10*time.Second); !ok {
		t.Fatalf("the client did not release: %q", clientLines(log))
	}
	// Kea deletes a released lease, or keeps it as expired-reclaimed (state 2, lease affinity): either way it is no lease any more
	deadline := time.Now().Add(10 * time.Second)
	for b.activeKeaLease(testbed.ClientAMAC) != "" {
		if time.Now().After(deadline) {
			t.Fatalf("Kea still holds %s for the client after its release", b.activeKeaLease(testbed.ClientAMAC))
		}
		time.Sleep(100 * time.Millisecond)
	}
	client.Stop()
	// a reclaimed lease keeps its address for the client (lease affinity), and Kea gives it again instead of the address asked for
	// (CI run 46567317749): it goes, so the client gets the second address
	ls, err := b.kc.Leases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if strings.EqualFold(l.MAC, testbed.ClientAMAC) {
			if err := b.kc.DeleteLease(context.Background(), l.IP); err != nil {
				t.Fatal(err)
			}
		}
	}
	log2, _ := b.udhcpcProcess(b.top.A, 8, "-r", second)
	line, ok = waitLine(t, log2, "bound", 1, 30*time.Second)
	if !ok || field(line, "ip") != second {
		t.Fatalf("the second lease: %q (client log %q)", line, clientLines(log2))
	}
	start := time.Now()
	b.waitPlanAddr(second, 3*time.Second)
	t.Logf("the DNS plan followed the new lease after %v", time.Since(start).Round(10*time.Millisecond))
	if dev := b.e.Snapshot().DNS.Devices[namesCamID]; dev.Status != domain.DNSResolves {
		t.Errorf("the device's DNS name after the new lease: %+v", dev)
	}
	if got := b.st.ActiveID(); got != rev {
		t.Errorf("the new lease made a revision: %d → %d", rev, got)
	}
	var ptrs []string // the reverse names of the new address: exactly the device's
	for _, r := range b.e.Snapshot().DNS.Reverse {
		if r.Address.String() == first {
			t.Errorf("the released address still has a PTR: %+v", r)
		}
		if r.Address.String() == second {
			ptrs = append(ptrs, r.Name)
		}
	}
	if len(ptrs) != 1 || !strings.EqualFold(ptrs[0], "kamera-flur-1.lab.internal") {
		t.Errorf("the PTR of the new address %s: %v, want kamera-flur-1.lab.internal", second, ptrs)
	}
}

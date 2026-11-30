package engine_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/executor"
	"github.com/Andste82/chaos-gateway/internal/linux"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// The presence of devices (issue #164): a device that has been quiet for the probe interval of its network is asked
// once with an ARP request (the executor puts its neighbor entry into PROBE); an answer keeps it online, no answer makes
// it offline a few seconds later, and a device that gives signs of life on its own is never asked.

func staleNeighbor(ip, mac string) linux.Neighbor {
	return linux.Neighbor{Dst: ip, Dev: "br-iot", LLAddr: mac, State: []string{"STALE"}}
}

// failedNeighbor is an entry the kernel could not confirm: no MAC address any more.
func failedNeighbor(ip string) linux.Neighbor {
	return linux.Neighbor{Dst: ip, Dev: "br-iot", State: []string{"FAILED"}}
}

// withProbeInterval sets the probe interval of the network of the device.
func withProbeInterval(d string) func(*model.Configuration) {
	return func(c *model.Configuration) {
		withDHCPAndDevice(c)
		n := (*c.Networks)[iotID]
		lan, _ := n.AsLanNetwork()
		lan.Presence = &model.NetworkPresence{ProbeInterval: ptr(d)}
		_ = n.FromLanNetwork(lan)
		(*c.Networks)[iotID] = n
	}
}

// presenceHarness is a gateway with the configured device online and its neighbor entry gone stale.
func presenceHarness(t *testing.T, mod func(*model.Configuration)) *harness {
	t.Helper()
	h, _ := dhcpHarness(t)
	h.mustApply(h.revision(mod))
	h.observe() // the first reading only learns
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg)})
	h.observe()
	if d := h.device(devID); d == nil || !d.Online {
		t.Fatalf("the device is not online: %+v", d)
	}
	h.k.SetNeighbors([]linux.Neighbor{staleNeighbor("10.10.0.31", macCfg)})
	h.k.NeighborProbes()
	return h
}

func TestAQuietDeviceIsAskedOnceAndStaysOnlineWhileItAnswers(t *testing.T) {
	h := presenceHarness(t, withDHCPAndDevice)
	ch, cancel := h.e.Subscribe()
	defer cancel()

	h.clk.Advance(domain.DefaultProbeInterval - time.Second)
	h.observe()
	if p := h.k.NeighborProbes(); len(p) != 0 {
		t.Fatalf("asked before the probe interval: %v", p)
	}
	h.clk.Advance(time.Second)
	h.observe()
	if p := h.k.NeighborProbes(); strings.Join(p, ",") != "br-iot 10.10.0.31" {
		t.Fatalf("probes after the probe interval: %v", p)
	}
	if d := h.device(devID); !d.Online {
		t.Errorf("offline while it is asked: %+v", d)
	}
	// still waiting for the answer: not asked again
	h.clk.Advance(time.Second)
	h.observe()
	if p := h.k.NeighborProbes(); len(p) != 0 {
		t.Errorf("asked twice: %v", p)
	}

	// the device answers: the entry is REACHABLE, a sign of life
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg)})
	h.clk.Advance(time.Second)
	h.observe()
	answered := h.device(devID)
	if !answered.Online || !answered.LastSeen.Equal(h.clk.Now()) {
		t.Fatalf("the answer is no sign of life: %+v", answered)
	}

	// quiet again: asked again only after another probe interval, and online all the time
	h.k.SetNeighbors([]linux.Neighbor{staleNeighbor("10.10.0.31", macCfg)})
	for range 10 {
		h.clk.Advance(domain.DefaultProbeInterval / 10)
		h.observe()
		if d := h.device(devID); !d.Online {
			t.Fatalf("offline while it is quiet: %+v", d)
		}
	}
	if p := h.k.NeighborProbes(); strings.Join(p, ",") != "br-iot 10.10.0.31" {
		t.Errorf("probes of the second quiet spell: %v", p)
	}
	if ev := events(ch); has(ev, engine.EventDeviceOffline) {
		t.Errorf("an offline event for a device that answers: %v", ev)
	}
}

func TestADeviceThatDoesNotAnswerIsOfflineSoonAfterItWasAsked(t *testing.T) {
	h := presenceHarness(t, withProbeInterval("20s"))
	ch, cancel := h.e.Subscribe()
	defer cancel()

	h.clk.Advance(20 * time.Second)
	h.observe()
	if p := h.k.NeighborProbes(); len(p) != 1 {
		t.Fatalf("probes after the network's probe interval: %v", p)
	}
	// the kernel's requests go unanswered: the entry fails
	h.k.SetNeighbors([]linux.Neighbor{failedNeighbor("10.10.0.31")})
	h.clk.Advance(engine.ProbeAnswer - time.Second)
	h.observe()
	if d := h.device(devID); !d.Online {
		t.Errorf("offline before the answer could have come: %+v", d)
	}
	h.clk.Advance(time.Second)
	h.observe()
	if d := h.device(devID); d.Online {
		t.Errorf("online without an answer: %+v", d)
	}
	if ev := events(ch); !has(ev, engine.EventDeviceOffline) {
		t.Errorf("%v", ev)
	}
	// an offline device is not asked
	h.k.SetNeighbors([]linux.Neighbor{staleNeighbor("10.10.0.31", macCfg)})
	h.clk.Advance(time.Minute)
	h.observe()
	if p := h.k.NeighborProbes(); len(p) != 0 {
		t.Errorf("an offline device was asked: %v", p)
	}
}

// The kernel asks on its own when the gateway has something to send to a device (a server's answer to a device that was
// just unplugged): its entry is FAILED before the probe interval is over, and gone from the readings. That is an
// unanswered probe too: the device is offline at the probe interval, not after the 60 s of a device the gateway cannot
// ask (the level 1 run of PR #168 found this).
func TestADeviceWhoseEntryTheKernelFailedIsOfflineAtTheProbeInterval(t *testing.T) {
	h := presenceHarness(t, withProbeInterval("20s"))
	h.clk.Advance(5 * time.Second)
	h.k.SetNeighbors([]linux.Neighbor{failedNeighbor("10.10.0.31")})
	h.observe()
	h.clk.Advance(14 * time.Second)
	h.observe()
	if d := h.device(devID); !d.Online {
		t.Errorf("offline before the probe interval: %+v", d)
	}
	h.clk.Advance(time.Second)
	h.observe()
	if d := h.device(devID); d.Online {
		t.Errorf("online at the probe interval although the kernel got no answer: %+v", d)
	}
	if p := h.k.NeighborProbes(); len(p) != 0 {
		t.Errorf("a failed entry was probed: %v", p)
	}
	// it comes back: online at once
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg)})
	h.clk.Advance(time.Second)
	h.observe()
	if d := h.device(devID); !d.Online {
		t.Errorf("offline after it came back: %+v", d)
	}
}

// A probe that does not reach the kernel (the executor refuses it) is asked for again, and the device stays online for
// probeTimeout past the probe interval, then is offline.
func TestADeviceWhoseProbeFailsIsOfflineAfterTheProbeTimeout(t *testing.T) {
	h := presenceHarness(t, withProbeInterval("20s"))
	var refused int
	h.k.SetFail(func(argv []string, stdin string) *executor.Result {
		if strings.Contains(stdin, "nud probe") {
			refused++
			return &executor.Result{Exit: 1, Stderr: "RTNETLINK answers: Operation not permitted\n"}
		}
		return nil
	})
	for s := time.Duration(0); s < 20*time.Second+engine.ProbeTimeout; s += time.Second {
		h.clk.Advance(time.Second)
		h.observe()
		if d := h.device(devID); s+time.Second < 20*time.Second+engine.ProbeTimeout && !d.Online {
			t.Fatalf("offline %v after its last sign of life: %+v", s+time.Second, d)
		}
	}
	if d := h.device(devID); d.Online {
		t.Errorf("online %v after its last sign of life: %+v", 20*time.Second+engine.ProbeTimeout, d)
	}
	// asked every probeRetry (5 s) while the probe fails, not every reading
	if want := int(engine.ProbeTimeout / (5 * time.Second)); refused < want-1 || refused > want+1 {
		t.Errorf("the probe was tried %d times, want about %d", refused, want)
	}
}

// probe_interval 0s turns the requests off: a quiet device is offline OfflineAfter after its last sign of life, as before.
func TestANetworkWithoutProbesKeepsTheTimeout(t *testing.T) {
	h := presenceHarness(t, withProbeInterval("0s"))
	h.clk.Advance(engine.OfflineAfter - time.Second)
	h.observe()
	if d := h.device(devID); !d.Online {
		t.Errorf("offline before the timeout: %+v", d)
	}
	h.clk.Advance(time.Second)
	h.observe()
	if d := h.device(devID); d.Online {
		t.Errorf("online after the timeout: %+v", d)
	}
	if p := h.k.NeighborProbes(); len(p) != 0 {
		t.Errorf("asked although the network asks no device: %v", p)
	}
}

// A device that gives signs of life on its own is never asked: here its entry is confirmed at every reading.
func TestADeviceThatTalksIsNeverAsked(t *testing.T) {
	h := presenceHarness(t, withProbeInterval("10s"))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg)})
	for range 60 {
		h.clk.Advance(time.Second)
		h.observe()
	}
	if p := h.k.NeighborProbes(); len(p) != 0 {
		t.Errorf("a device that talks was asked: %v", p)
	}
	if d := h.device(devID); !d.Online {
		t.Errorf("%+v", d)
	}
}

// An entry the kernel does not put into PROBE was not asked (issue #164, review of PR #168): one that the garbage
// collector removed between the reading and the request, or one the kernel found FAILED on its own meanwhile ("No link
// layer address given"). No request went out, so the device is not offline ProbeAnswer after it; with its entry gone the
// gateway cannot ask it, and it is offline after the time of such a device.
func TestADeviceWhoseEntryIsGoneWhenItIsAskedIsNotCountedAsAsked(t *testing.T) {
	for name, stderr := range map[string]string{
		"gone":   "RTNETLINK answers: No such file or directory\nCommand failed -:1\n",
		"failed": "Error: No link layer address given.\nCommand failed -:1\n",
	} {
		t.Run(name, func(t *testing.T) {
			h := presenceHarness(t, withProbeInterval("20s"))
			var tried int
			h.k.SetFail(func(argv []string, stdin string) *executor.Result {
				if strings.Contains(stdin, "nud probe") {
					tried++
					return &executor.Result{Exit: 1, Stderr: stderr}
				}
				return nil
			})
			h.clk.Advance(20 * time.Second)
			h.observe()
			if tried != 1 {
				t.Fatalf("the device was asked %d times", tried)
			}
			h.k.SetNeighbors(nil) // the entry is gone from the readings
			fallback := max(engine.OfflineAfter, 20*time.Second+engine.ProbeTimeout)
			for s := 20 * time.Second; s+time.Second < fallback; s += time.Second {
				h.clk.Advance(time.Second)
				h.observe()
				if d := h.device(devID); !d.Online {
					t.Fatalf("offline %v after its last sign of life, without a request: %+v", s+time.Second, d)
				}
			}
			h.clk.Advance(time.Second)
			h.observe()
			if d := h.device(devID); d.Online {
				t.Errorf("online %v after its last sign of life: %+v", fallback, d)
			}
		})
	}
}

// A FAILED entry of an address a device had does not make it offline while it has a usable entry for another (an old
// address, an alias it dropped): the gateway asks it there, and its answer keeps it online (review of PR #168).
func TestAFailedEntryOfAnotherAddressDoesNotTakeAnAnsweringDeviceOffline(t *testing.T) {
	h := presenceHarness(t, withProbeInterval("20s"))
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg), neighbor("10.10.0.99", macCfg)})
	h.observe()
	if d := h.device(devID); len(d.Addresses) != 2 {
		t.Fatalf("the device does not have both addresses: %+v", d)
	}
	// it drops 10.10.0.99, which the gateway still has something to send to: the kernel's own requests fail
	h.k.SetNeighbors([]linux.Neighbor{staleNeighbor("10.10.0.31", macCfg), failedNeighbor("10.10.0.99")})
	for range 20 {
		h.clk.Advance(time.Second)
		h.observe()
		if d := h.device(devID); !d.Online {
			t.Fatalf("offline while its other address is not asked yet: %+v", d)
		}
	}
	if p := h.k.NeighborProbes(); strings.Join(p, ",") != "br-iot 10.10.0.31" {
		t.Fatalf("probes: %v", p)
	}
	// it answers on the address it has
	h.k.SetNeighbors([]linux.Neighbor{neighbor("10.10.0.31", macCfg), failedNeighbor("10.10.0.99")})
	for range 3 {
		h.clk.Advance(time.Second)
		h.observe()
		if d := h.device(devID); !d.Online {
			t.Fatalf("offline although it answered: %+v", d)
		}
	}
}

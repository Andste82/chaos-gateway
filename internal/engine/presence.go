package engine

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/executor"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// The presence of devices (plan §2.3, issue #164). A device that has been quiet for the probe interval of its network
// gets one ARP request from the gateway: the observation asks the executor to put the device's neighbor entries into
// PROBE, the kernel sends up to three unicast requests to the MAC address of the entry, one a second, and the next
// readings show the entry REACHABLE (a sign of life) or FAILED. A device that gives signs of life on its own is never
// asked, and a device is asked once per quiet spell.
const (
	// probeAnswer is how long the tracker waits for the answer to a probe that the executor has handed to the kernel:
	// the kernel's three requests take about three seconds, and the reading that sees the answer up to a poll more.
	probeAnswer = 5 * time.Second
	// probeTimeout is how long past the probe interval a device stays online while its probe has not reached the kernel
	// (the executor's queue holds it behind an apply, or refuses it), and how much longer than the probe interval a
	// device the gateway cannot ask stays online.
	probeTimeout = 30 * time.Second
	// probeRetry is how long the observation waits before it asks again for a probe that did not reach the kernel.
	probeRetry = 5 * time.Second
	// probeExecTimeout bounds one probe operation.
	probeExecTimeout = 10 * time.Second
)

// probeState is the probe of one device: when the observation last asked for it, and when the executor last handed one
// to the kernel.
type probeState struct {
	tried, done time.Time
}

// presence is the engine's part of the probes: which devices were asked when, and the operations in flight.
type presence struct {
	mu     sync.Mutex
	probes map[string]*probeState // by device id
	wg     sync.WaitGroup
}

// probeIntervals is the probe interval of every network of cfg, by network id.
func probeIntervals(cfg *model.Configuration) map[string]time.Duration {
	out := map[string]time.Duration{}
	if cfg == nil || cfg.Networks == nil {
		return out
	}
	for id, n := range *cfg.Networks {
		out[id] = domain.ProbeInterval(n)
	}
	return out
}

// probeEntries are the neighbor entries the gateway can ask for a device: those of its addresses, with one of its MAC
// addresses when it has any (an entry that points to another MAC is another device's now).
func probeEntries(addrs []netip.Addr, macs []string, neighbors []domain.Neighbor) []domain.Neighbor {
	var out []domain.Neighbor
	for _, n := range neighbors {
		if n.MAC == "" || n.Interface == "" || !containsAddr(addrs, n.IP) {
			continue
		}
		if len(macs) > 0 && !containsFold(macs, n.MAC) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// failedAny reports whether one of the addresses has a FAILED neighbor entry.
func failedAny(addrs, failed []netip.Addr) bool {
	for _, a := range failed {
		if containsAddr(addrs, a) {
			return true
		}
	}
	return false
}

func containsFold(l []string, s string) bool {
	for _, x := range l {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// onlineAt decides whether a device is online at `at` (plan §2.3): last is its last sign of life, interval the probe
// interval of its network (0: no probes), probeable whether the gateway can ask it (it has a neighbor entry), probed
// when the executor last handed a probe of it to the kernel, failed when a reading first found a neighbor entry of it
// FAILED.
func (t *tracker) onlineAt(at, last, probed, failed time.Time, interval time.Duration, probeable bool) bool {
	if last.IsZero() {
		return false
	}
	if probed.After(last) {
		// asked since its last sign of life: the answer would have been one. Its entry may be gone by now (FAILED), and
		// with it the address that put it into its network.
		return at.Sub(probed) < probeAnswer
	}
	quiet := at.Sub(last)
	if interval <= 0 {
		return quiet < t.offlineAfter
	}
	if failed.After(last) {
		// the kernel asked on its own (the gateway had something to send to it) and got no answer: what a probe at the
		// interval would find. Not before the interval, so that a sign of life that the conntrack read brings late does
		// not make a device that just went offline online again.
		return quiet < interval
	}
	if !probeable {
		return quiet < max(t.offlineAfter, interval+probeTimeout)
	}
	return quiet < interval+probeTimeout
}

// probeQuiet asks the kernel to probe the neighbor entries of the devices that were online and have been quiet for the
// probe interval of their network, once per quiet spell, and returns when the last probe of each device reached the
// kernel (observation.Probed). It reads the devices of the last step (snap) and the neighbors of this reading; the
// operation runs beside the observation, which does not wait for the executor's queue.
func (e *Engine) probeQuiet(ctx context.Context, snap *Snapshot, neighbors []domain.Neighbor, at time.Time) map[string]time.Time {
	intervals := probeIntervals(snap.Config)
	p := &e.presence
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.probes == nil {
		p.probes = map[string]*probeState{}
	}
	known := make(map[string]bool, len(snap.Devices))
	var entries []executor.NeighProbeEntry
	var owners []string // the device of each entry
	for _, d := range snap.Devices {
		known[d.ID] = true
		interval := intervals[d.Network]
		if !d.Online || interval <= 0 || at.Sub(d.LastSeen) < interval {
			continue
		}
		st := p.probes[d.ID]
		if st == nil {
			st = &probeState{}
			p.probes[d.ID] = st
		}
		if st.done.After(d.LastSeen) || (st.tried.After(d.LastSeen) && at.Sub(st.tried) < probeRetry) {
			continue // asked in this quiet spell, or the request is still on its way
		}
		n := len(entries)
		for _, nb := range probeEntries(d.Addresses, d.MACs, neighbors) {
			if nb.Stale { // a confirmed entry is a sign of life already
				entries = append(entries, executor.NeighProbeEntry{Dev: nb.Interface, Address: nb.IP.String()})
				owners = append(owners, d.ID)
			}
		}
		if len(entries) > n {
			st.tried = at
		}
	}
	for id := range p.probes {
		if !known[id] {
			delete(p.probes, id)
		}
	}
	out := make(map[string]time.Time, len(p.probes))
	for id, st := range p.probes {
		if !st.done.IsZero() {
			out[id] = st.done
		}
	}
	if len(entries) > 0 {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			e.runProbes(ctx, entries, owners)
		}()
	}
	return out
}

// runProbes hands the probes to the executor and records when they reached the kernel: for a device of which the kernel
// put at least one entry into PROBE. An entry it refused was gone or had no MAC address to ask any more (NeighProbeResult),
// so no request went out for it; a device with only such entries was not asked, and the tracker goes by its last sign of
// life and a FAILED entry instead.
func (e *Engine) runProbes(ctx context.Context, entries []executor.NeighProbeEntry, owners []string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeExecTimeout)
	defer cancel()
	go func() {
		// the engine's end ends the wait for the executor too
		select {
		case <-e.ctx.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	ns := executor.Target{NS: e.cfg.Namespace}
	asked := map[string]bool{}
	for start := 0; start < len(entries); start += executor.MaxNeighProbes {
		end := min(start+executor.MaxNeighProbes, len(entries))
		out, err := e.cfg.Exec.Do(ctx, &executor.NeighProbe{Target: ns, Entries: entries[start:end]})
		var res executor.NeighProbeResult
		if err == nil && len(out.Data) == 1 {
			err = json.Unmarshal(out.Data[0], &res)
		}
		if err != nil {
			e.cfg.Log.Warn("cannot probe quiet devices", "entries", end-start, "error", err)
			continue // tried stays: the observation asks again after probeRetry
		}
		for i := start; i < end; i++ {
			if !slices.Contains(res.Missed, i-start) {
				asked[owners[i]] = true
			}
		}
	}
	done := e.cfg.Clock.Now()
	p := &e.presence
	p.mu.Lock()
	for id := range asked {
		if st := p.probes[id]; st != nil {
			st.done = done
		}
	}
	p.mu.Unlock()
}

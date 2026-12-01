package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Andste82/chaos-gateway/internal/compiler"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/executor"
	"github.com/Andste82/chaos-gateway/internal/kea"
	"github.com/Andste82/chaos-gateway/internal/linux"
)

// observeTimeout bounds one reading.
const observeTimeout = 10 * time.Second

// probeResyncEvery is the shortest time between two resyncs that the observation asks for because a probe has no DHCP client.
const probeResyncEvery = 30 * time.Second

// PollObserved reads what the gateway sees (the neighbor table, the connections, the DHCP leases)
// every interval and whenever TriggerObserve asks for it, and hands it to the state owner, which works
// out identity and device state and emits the device events (plan §2.3). It runs until ctx or the
// engine ends.
func (e *Engine) PollObserved(ctx context.Context, interval time.Duration) error {
	if !e.started {
		return fmt.Errorf("engine: not started")
	}
	if !e.pollingObserved.CompareAndSwap(false, true) {
		return fmt.Errorf("engine: the observed state is polled already")
	}
	if interval <= 0 {
		interval = time.Second
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-e.ctx.Done():
		case <-ctx.Done():
		}
		cancel()
	}()
	e.sup.Go(ctx, "engine.poll-observed", func(ctx context.Context) error {
		tick := e.cfg.Clock.NewTicker(interval)
		defer tick.Stop()
		for {
			fromTick := false
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C():
				fromTick = true
			case <-e.observeNow:
				// a burst of triggers is one reading: wait a moment for the rest of the burst
				select {
				case <-ctx.Done():
					return nil
				case <-e.cfg.Clock.After(debounce):
				}
				for drained := false; !drained; {
					select {
					case <-e.observeNow:
					default:
						drained = true
					}
				}
			}
			if err := e.readObserved(ctx, fromTick); err != nil && ctx.Err() == nil {
				e.cfg.Log.Warn("cannot read the observed state", "error", err)
			}
		}
	})
	return nil
}

// debounce is how long a trigger waits for further ones.
const debounce = 100 * time.Millisecond

// TriggerObserve asks the poller to read now. Many calls in a short time cost one reading.
func (e *Engine) TriggerObserve() {
	select {
	case e.observeNow <- struct{}{}:
	default:
	}
}

// ObserveNow reads and hands the observation to the state owner, returning when it has taken it
// (tests; the poller does the same on its own).
func (e *Engine) ObserveNow(ctx context.Context) error { return e.readObservedWait(ctx, true, false) }

func (e *Engine) readObserved(ctx context.Context, fromTick bool) error {
	return e.readObservedWait(ctx, false, fromTick)
}

func (e *Engine) readObservedWait(ctx context.Context, wait, fromTick bool) error {
	ctx, cancel := context.WithTimeout(ctx, observeTimeout)
	defer cancel()
	snap := e.Snapshot()
	obs := observation{At: e.cfg.Clock.Now(), Active: map[netip.Addr]bool{}, Peers: snap.WireGuard}
	ns := executor.Target{NS: e.cfg.Namespace}

	out, err := e.cfg.Exec.Do(ctx, &executor.Read{Target: ns, What: executor.ReadNeighbors})
	if err != nil {
		return err
	}
	var neigh []linux.Neighbor
	if len(out.Data) > 0 {
		if err := json.Unmarshal(out.Data[0], &neigh); err != nil {
			return err
		}
	}
	obs.Probes = e.readProbes(ctx, snap, ns)
	nets := bridgeNetworks(snap.Bridges)
	seen := e.neighborsSeen(neigh, obs.At)
	for _, n := range neigh {
		nid, isTest := nets[n.Dev]
		if isTest && n.Failed() {
			if ip, err := netip.ParseAddr(n.Dst); err == nil {
				obs.Failed = append(obs.Failed, ip)
			}
		}
		if !isTest || !n.Usable() {
			continue
		}
		ip, err := netip.ParseAddr(n.Dst)
		if err != nil {
			continue
		}
		obs.Neighbors = append(obs.Neighbors, domain.Neighbor{IP: ip, MAC: n.LLAddr, Interface: n.Dev, Network: nid, Stale: n.Stale(), Seen: seen[neighKey(n)]})
	}
	obs.Probed = e.probeQuiet(ctx, snap, obs.Neighbors, obs.At)
	// the connections: addresses that are in use, and hosts behind tunnels. Once a watch streams
	// (M6a-04), the ticker's own re-read is a fallback only, at most every conntrackFallback: the
	// watch already triggers a fresh read whenever something actually changed.
	reuse := fromTick && e.conntrackWatching.Load() && e.conntrackFresh()
	// the connections the watch saw end are taken before the read (issue #91): one that ends while
	// the read runs is still in it, or is reported after it, and then waits for the next read
	var ended []FlowCounters
	if !reuse {
		ended = e.takeEnded()
	}
	if reuse {
		obs.Active, obs.UnknownSources = e.lastActive()
	} else if cout, err := e.cfg.Exec.Do(ctx, &executor.Read{Target: ns, What: executor.ReadConntrack}); err == nil && len(cout.Data) > 0 {
		var flows []linux.Conntrack
		if json.Unmarshal(cout.Data[0], &flows) == nil {
			behind := routedPrefixes(snap)
			seen := map[netip.Addr]bool{}
			obs.ConntrackRead = true
			obs.Ended = ended
			for _, f := range flows {
				fc, forwarded, ok := flowCounters(f)
				if !ok {
					continue
				}
				ip := fc.Src
				obs.Active[ip] = true
				if forwarded {
					obs.Active[fc.Dst] = true
				}
				obs.Flows = append(obs.Flows, fc)
				if !seen[ip] && inAny(behind, ip) {
					seen[ip] = true
					obs.UnknownSources = append(obs.UnknownSources, ip)
				}
			}
			sort.Slice(obs.UnknownSources, func(i, j int) bool { return obs.UnknownSources[i].Less(obs.UnknownSources[j]) })
			// a flow to an address a DNS-derived set holds keeps its element alive (plan §2.6)
			e.hosts.refresh(ctx, obs.Flows)
		}
		e.setActive(obs.Active, obs.UnknownSources)
		e.markConntrackRead()
	} else if err != nil {
		// a failed read is not "no connections": the addresses that were in use stay in use
		e.logObserveError(err)
		obs.ObserveError = err.Error()
		obs.Active, obs.UnknownSources = e.lastActive()
	}
	if !obs.ConntrackRead {
		e.returnEnded(ended) // no read to count them in: they wait for the next one
	}
	if e.cfg.DHCP != nil {
		ls, err := e.cfg.DHCP.Leases(ctx)
		if err != nil {
			e.cfg.Log.Debug("cannot read the DHCP leases", "error", err)
		}
		if ls, ok := e.lastLeases(ls, err); ok {
			obs.Leases = leasesOf(ls, snap.KeaNetworks, obs.At)
		} else {
			obs.LeasesUnknown = true
		}
	}
	var reply chan struct{}
	if wait {
		reply = make(chan struct{}, 1)
	}
	if err := e.send(ctx, cmdObserved{obs: obs, reply: reply}); err != nil {
		e.returnEnded(obs.Ended) // the state owner never got the read: they wait for the next one
		return err
	}
	if wait {
		_, err := wait2(ctx, e, reply)
		e.presence.wg.Wait() // the probes this reading asked for have reached the kernel, or failed (tests)
		return err
	}
	return nil
}

func wait2[T any](ctx context.Context, e *Engine, ch <-chan T) (T, error) { return wait(ctx, e, ch) }

// neighborsSeen returns when each entry of the neighbor table was first read, and forgets the entries
// that are gone: an entry that comes back counts as new.
func (e *Engine) neighborsSeen(neigh []linux.Neighbor, now time.Time) map[string]time.Time {
	e.neighMu.Lock()
	defer e.neighMu.Unlock()
	out := make(map[string]time.Time, len(neigh))
	for _, n := range neigh {
		k := neighKey(n)
		if t, ok := e.neighSeen[k]; ok {
			out[k] = t
		} else {
			out[k] = now
		}
	}
	e.neighSeen = out // a new map on every read: the caller may keep the one it got
	return out
}

func neighKey(n linux.Neighbor) string { return n.Dev + " " + n.Dst + " " + strings.ToLower(n.LLAddr) }

// forwardTarget returns the device a translated connection was sent to (a port forward, M35a): the
// reply's source when it is not the original destination. A forwarded connection's original source is
// the peer behind the entry interface, so without it a device that only answers forwards would never
// count as in use, and its stale neighbor entry would lose the address its forward sends to. The
// service redirect of the DNS proxy is translated too; its peer is not a device.
func forwardTarget(f linux.Conntrack) (netip.Addr, bool) {
	r, err := netip.ParseAddr(f.Reply.Src)
	dst, derr := netip.ParseAddr(f.Original.Dst)
	if err != nil || derr != nil || !r.Is4() || r == dst || compiler.ServicePeerCIDR.Contains(r) {
		return netip.Addr{}, false
	}
	return r, true
}

// flowCounters turns a tracked connection into its counters: Src is the original source, Dst the
// original destination or, for a port forward, the target device (forwarded is then set), since a
// forward's traffic is the target device's, not the gateway address's.
func flowCounters(f linux.Conntrack) (fc FlowCounters, forwarded, ok bool) {
	ip, err := netip.ParseAddr(f.Original.Src)
	if err != nil {
		return FlowCounters{}, false, false
	}
	fc = FlowCounters{Key: flowID(f), Src: ip, Up: Traffic{f.Original.Packets, f.Original.Bytes}, Down: Traffic{f.Reply.Packets, f.Reply.Bytes}}
	if target, ok := forwardTarget(f); ok {
		fc.Dst, forwarded = target, true
	} else if dst, err := netip.ParseAddr(f.Original.Dst); err == nil {
		fc.Dst = dst
	}
	return fc, forwarded, true
}

// maxEnded bounds the destroyed connections kept for the next conntrack read: while nothing reads
// (the poller is not running), the oldest are kept and later ones dropped.
const maxEnded = 16384

// noteConntrackEvent keeps the final counters of a connection the conntrack watch reports destroyed
// (issue #91): with nf_conntrack_acct on, a [DESTROY] event carries what the connection moved over
// its whole life, including what it moved after the last read. Other events, and a destroy without
// counters, carry nothing to keep.
func (e *Engine) noteConntrackEvent(raw json.RawMessage) {
	var ev linux.ConntrackEvent
	if json.Unmarshal(raw, &ev) != nil || ev.Type != "destroy" {
		return
	}
	if ev.Original.Packets == 0 && ev.Reply.Packets == 0 && ev.Original.Bytes == 0 && ev.Reply.Bytes == 0 {
		return
	}
	fc, _, ok := flowCounters(ev.Conntrack)
	if !ok {
		return
	}
	e.endedMu.Lock()
	defer e.endedMu.Unlock()
	if len(e.ended) < maxEnded {
		e.ended = append(e.ended, fc)
	}
}

// takeEnded returns the destroyed connections kept since the last take, oldest first, and forgets them.
func (e *Engine) takeEnded() []FlowCounters {
	e.endedMu.Lock()
	defer e.endedMu.Unlock()
	out := e.ended
	e.ended = nil
	return out
}

// returnEnded puts taken connections back, ahead of the ones that ended since, when the read they were
// taken for did not happen.
func (e *Engine) returnEnded(ended []FlowCounters) {
	if len(ended) == 0 {
		return
	}
	e.endedMu.Lock()
	defer e.endedMu.Unlock()
	all := append(ended, e.ended...)
	if len(all) > maxEnded {
		all = all[:maxEnded]
	}
	e.ended = all
}

func (e *Engine) setActive(a map[netip.Addr]bool, unknown []netip.Addr) {
	e.activeMu.Lock()
	e.active, e.unknown = a, unknown
	e.activeMu.Unlock()
}

// lastLeases keeps the leases of a successful read and returns them, or, when the read failed (Kea's control socket not
// up yet after a start, Kea restarting, a page that timed out), the leases of the last read that worked: a failed read
// is not "no leases", and a device known only by its lease keeps its address and its DNS name (issue #166). A lease
// that ran out meanwhile is still judged by the observation's time (leasesOf). ok is false before any read worked.
func (e *Engine) lastLeases(ls []kea.Lease, err error) ([]kea.Lease, bool) {
	e.leasesMu.Lock()
	defer e.leasesMu.Unlock()
	if err == nil {
		e.leases, e.leasesRead = ls, true
		return ls, true
	}
	return e.leases, e.leasesRead
}

// lastActive returns what the last conntrack read found: the addresses in use and the hosts behind a
// router, which an observation that does not read conntrack carries over (a host known only by its
// connections would otherwise lose its address between two reads).
func (e *Engine) lastActive() (map[netip.Addr]bool, []netip.Addr) {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	out := make(map[netip.Addr]bool, len(e.active))
	for a := range e.active {
		out[a] = true
	}
	return out, append([]netip.Addr(nil), e.unknown...)
}

// conntrackFresh reports whether conntrack was read within conntrackFallback (M6a-04): while a
// watch streams, the ticker-driven poll trusts that to notice a real change and skips a read it
// would otherwise redo every second for nothing.
func (e *Engine) conntrackFresh() bool {
	e.conntrackMu.Lock()
	defer e.conntrackMu.Unlock()
	return !e.lastConntrack.IsZero() && e.cfg.Clock.Now().Sub(e.lastConntrack) < conntrackFallback
}

func (e *Engine) markConntrackRead() {
	e.conntrackMu.Lock()
	e.lastConntrack = e.cfg.Clock.Now()
	e.conntrackMu.Unlock()
}

// bridgeNetworks maps the bridge of each local test network to its network.
func bridgeNetworks(bridges []compiler.Bridge) map[string]string {
	m := map[string]string{}
	for _, b := range bridges {
		m[b.Name] = b.NetworkID
	}
	return m
}

// routedPrefixes are the networks behind a router this gateway does not itself assign addresses in:
// the networks of WireGuard clients, the routes of links, and a LAN network's own downstream routes
// (plan §2.3, "identifies such devices by IP"). A source address in one of them is a host behind a
// router, not the gateway's direct neighbor, so it can only become a device by address.
func routedPrefixes(s *Snapshot) []netip.Prefix {
	var out []netip.Prefix
	for _, w := range s.WireGuardInterfaces {
		for _, p := range w.Peers {
			for _, r := range p.Routes {
				if pf, err := netip.ParsePrefix(r); err == nil && pf.Bits() < 32 {
					out = append(out, pf)
				}
			}
		}
	}
	for _, b := range s.Bridges {
		for _, r := range b.Routes {
			if pf, err := netip.ParsePrefix(r); err == nil {
				out = append(out, pf)
			}
		}
	}
	return out
}

// wireGuardNetworkOf finds the WireGuard network an address belongs to: the interface's own subnet
// (a hub's clients), or a peer's routed prefixes (a client network, a link's static routes).
func wireGuardNetworkOf(ifaces []compiler.WGInterface, addr netip.Addr) string {
	for _, w := range ifaces {
		if w.Address.Masked().Contains(addr) {
			return w.NetworkID
		}
		for _, p := range w.Peers {
			for _, r := range p.Routes {
				if pf, err := netip.ParsePrefix(r); err == nil && pf.Contains(addr) {
					return w.NetworkID
				}
			}
		}
	}
	return ""
}

func inAny(ps []netip.Prefix, ip netip.Addr) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// LeaseEvent takes a lease event from the DHCP server's hook (plan §2.7): it becomes an event of
// the stream and makes the poller read at once, so the device and its address appear within a moment.
func (e *Engine) LeaseEvent(ev kea.Event) {
	data := map[string]any{"event": ev.Name, "ip": ev.IP.String(), "mac": ev.MAC}
	if ev.Hostname != "" {
		data["hostname"] = ev.Hostname
	}
	if nid, ok := e.Snapshot().KeaNetworks[ev.SubnetID]; ok {
		data["network"] = nid
	}
	if ev.ValidLifetime > 0 {
		data["lease_time"] = ev.ValidLifetime
	}
	e.Emit(EventDHCPLease, data)
	e.TriggerObserve()
}

// Flow is a tracked connection with the device it belongs to.
type Flow struct {
	ID       string
	Device   string
	Network  string
	Protocol string
	Src, Dst netip.Addr
	// NatSrc is the address the connection has after NAT, when it differs from Src.
	NatSrc       netip.Addr
	SPort, DPort int
	State        string
	Upload       Traffic
	Download     Traffic
	// Service is set when the flow is redirected into the service namespace (plan §3.3).
	Service string
	// Forwarded is set for a connection that came in through a port forward (M35a): Src is the peer behind the entry
	// side, Dst the entry side's address, and Device and Network are the target's.
	Forwarded bool
	// StartedAt is when the connection was first tracked (M6a-03); zero when `nf_conntrack_timestamp`
	// has not reported it yet (just after the gateway starts, before the first full apply).
	StartedAt time.Time
}

// Traffic is the volume of one direction of a flow.
type Traffic struct{ Packets, Bytes int64 }

// Flows returns the tracked connections of the test networks, each with its device (plan §2.3).
func (e *Engine) Flows(ctx context.Context) ([]Flow, error) {
	ctx, cancel := context.WithTimeout(ctx, observeTimeout)
	defer cancel()
	out, err := e.cfg.Exec.Do(ctx, &executor.Read{Target: executor.Target{NS: e.cfg.Namespace}, What: executor.ReadConntrack})
	if err != nil {
		return nil, err
	}
	var raw []linux.Conntrack
	if len(out.Data) > 0 {
		if err := json.Unmarshal(out.Data[0], &raw); err != nil {
			return nil, err
		}
	}
	snap := e.Snapshot()
	var flows []Flow
	for _, c := range raw {
		src, err1 := netip.ParseAddr(c.Original.Src)
		dst, err2 := netip.ParseAddr(c.Original.Dst)
		if err1 != nil || err2 != nil {
			continue
		}
		f := Flow{Protocol: c.Proto, Src: src, Dst: dst, SPort: c.Original.SPort, DPort: c.Original.DPort, State: flowState(c),
			Upload: Traffic{c.Original.Packets, c.Original.Bytes}, Download: Traffic{c.Reply.Packets, c.Reply.Bytes}}
		if f.Protocol != "tcp" && f.Protocol != "udp" && f.Protocol != "icmp" {
			f.Protocol = "other"
		}
		if r, err := netip.ParseAddr(c.Reply.Dst); err == nil && r != src {
			f.NatSrc = r
		}
		if dev, ok := snap.Identity.OwnerOf(src); ok {
			f.Device = dev
		}
		for _, b := range snap.Bridges {
			if b.Address.Masked().Contains(src) {
				f.Network = b.NetworkID
			}
		}
		if f.Network == "" {
			f.Network = wireGuardNetworkOf(snap.WireGuardInterfaces, src)
		}
		if r, err := netip.ParseAddr(c.Reply.Src); err == nil && r == compiler.ServicePeerCIDR.Addr() {
			// the port the reply comes from is the service's: the DNS proxy's, or one of the NTP server's (the NTP port, the
			// ports of the destination selectors, and NTS key establishment which it refuses)
			f.Service = "dns_proxy"
			if isNTPServicePort(c.Proto, c.Reply.SPort) {
				f.Service = "ntp_server"
			}
		}
		// a connection that a TLS case selected for the responder carries the conntrack mark of the selection (compiler/tls.go):
		// its addresses are unchanged, so the mark is what tells
		if c.Mark&compiler.TLSConnMarkBit != 0 && f.Service == "" && c.Proto == "tcp" {
			f.Service = "tls_responder"
		}
		if f.Device == "" && f.Network == "" {
			// a connection from outside the test networks is a flow of the device a port forward sent it to (M26: the
			// flow view lists it, so it can be explained)
			target, ok := forwardTarget(c)
			if !ok {
				continue // not a flow of a test network
			}
			if dev, ok := snap.Identity.OwnerOf(target); ok {
				f.Device = dev
			}
			for _, b := range snap.Bridges {
				if b.Address.Masked().Contains(target) {
					f.Network = b.NetworkID
				}
			}
			if f.Device == "" && f.Network == "" {
				continue
			}
			f.Forwarded = true
		}
		f.ID = flowID(c)
		f.StartedAt = c.StartedAt
		flows = append(flows, f)
	}
	sort.Slice(flows, func(i, j int) bool { return flows[i].ID < flows[j].ID })
	return flows, nil
}

func flowState(c linux.Conntrack) string {
	if c.State != "" {
		return c.State
	}
	for _, f := range c.Flags {
		if f == "ASSURED" || f == "UNREPLIED" {
			return f
		}
	}
	return ""
}

func flowID(c linux.Conntrack) string {
	if c.Proto == "icmp" {
		// icmp has no ports: concurrent pings would otherwise share "icmp/src>dst" and collide in the
		// flow list's cursor paging (M6a-13). The echo id (and type/code, for completeness) tells them
		// apart; -1 marks a field conntrack did not report, so it still differs from a real 0.
		return fmt.Sprintf("%s/%s>%s/%d.%d.%d", c.Proto, c.Original.Src, c.Original.Dst,
			intOr(c.Original.ICMPType, -1), intOr(c.Original.ICMPCode, -1), intOr(c.Original.ICMPID, -1))
	}
	return c.Proto + "/" + c.Original.Src + ":" + strconv.Itoa(c.Original.SPort) + ">" + c.Original.Dst + ":" + strconv.Itoa(c.Original.DPort)
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// readProbes reads the probes' interfaces (plan §2.12): the MAC and the addresses of each configured probe whose namespace
// exists. A read that fails leaves the probes unobserved until the next one.
func (e *Engine) readProbes(ctx context.Context, snap *Snapshot, ns executor.Target) map[string]domain.ProbeObservation {
	if snap.Config == nil || snap.Config.Probes == nil || len(*snap.Config.Probes) == 0 {
		return nil
	}
	out, err := e.cfg.Exec.Do(ctx, &executor.Read{Target: ns, What: executor.ReadProbes})
	if err != nil || len(out.Data) == 0 {
		if err != nil {
			e.logObserveError(err)
		}
		return nil
	}
	var states []executor.ProbeNSState
	if json.Unmarshal(out.Data[0], &states) != nil {
		return nil
	}
	byNS := map[string]executor.ProbeNSState{}
	for _, st := range states {
		byNS[st.Name] = st
	}
	obs := map[string]domain.ProbeObservation{}
	clientless := false
	for id := range *snap.Config.Probes {
		st, ok := byNS[executor.ProbeNSPrefix+compiler.ProbeShort(id)]
		if !ok {
			continue
		}
		clientless = clientless || !st.DHCP
		po := domain.ProbeObservation{MAC: st.MAC}
		for _, a := range st.Addrs {
			if p, err := netip.ParsePrefix(a); err == nil {
				po.IPs = append(po.IPs, p.Addr())
			}
		}
		obs[strings.ToLower(id)] = po
	}
	if clientless {
		e.resyncProbes(ctx)
	}
	return obs
}

// resyncProbes applies the current revision again because a probe has no DHCP client: the clients are goroutines of the
// executor, so an executor that restarted left the namespaces and the addresses but nobody to renew the leases, and only an
// apply starts a client (apply.probeDiffers). It asks at most every probeResyncEvery, so a client that cannot start is
// tried again and not every second.
func (e *Engine) resyncProbes(ctx context.Context) {
	now := e.cfg.Clock.Now().UnixNano()
	if last := e.probeResyncAt.Load(); last != 0 && time.Duration(now-last) < probeResyncEvery {
		return
	}
	e.probeResyncAt.Store(now)
	_ = e.send(ctx, cmdResync{})
}

// isNTPServicePort reports whether a connection redirected into the service namespace ends on the NTP server: a UDP port
// it listens on or the TCP port of NTS key establishment.
func isNTPServicePort(proto string, port int) bool {
	switch proto {
	case "udp":
		return port == compiler.ServiceNTPPort || (port >= compiler.NTPRedirectPortBase && port < compiler.NTPRedirectPortBase+compiler.MaxNTPDestinations)
	case "tcp":
		return port == compiler.NTSKEPort
	}
	return false
}

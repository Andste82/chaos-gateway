package engine

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Andste82/chaos-gateway/internal/compiler"
	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// ErrUnknownDevice is returned by Explain for a device that is neither configured nor discovered.
var ErrUnknownDevice = errors.New("engine: no such device")

// ExplainQuery is one traffic tuple to explain: the device (or, without one, the source address)
// that opens the connection, the destination, and optionally the protocol and port.
type ExplainQuery struct {
	// Device is a device's name or UUID; empty when Src is given.
	Device string
	// Src is the source address; with a Device it overrides the address the device has now.
	Src netip.Addr
	// Dst is an IPv4 address or a hostname.
	Dst string
	// Protocol is tcp, udp, icmp, or empty.
	Protocol string
	// Port is the destination port, 0 when unspecified.
	Port int
}

// Explanation is the answer: the API's Explanation of the spec, field for field.
type Explanation struct {
	Generation  int64               `json:"generation"`
	Source      ExplainSource       `json:"source"`
	Destination *ExplainDestination `json:"destination,omitempty"`
	Access      ExplainAccess       `json:"access"`
	Forward     *ExplainForward     `json:"forward,omitempty"`
	Faults      []ExplainFamily     `json:"faults"`
	Service     string              `json:"service,omitempty"`
	Kernel      *ExplainKernel      `json:"kernel,omitempty"`
	Route       *ExplainRoute       `json:"route,omitempty"`
}

// ExplainSource is who opens the connection.
type ExplainSource struct {
	IP      string         `json:"ip,omitempty"`
	Device  *ExplainDevice `json:"device,omitempty"`
	Network *ExplainNamed  `json:"network,omitempty"`
	Groups  []string       `json:"groups,omitempty"`
}

// ExplainDevice is a device by id and name, with its name in the gateway's DNS (issue #166) for a configured device
// and a WireGuard client.
type ExplainDevice struct {
	ID   string           `json:"id"`
	Name string           `json:"name,omitempty"`
	DNS  *model.DeviceDns `json:"dns,omitempty"`
}

// ExplainNamed is an object by id and name.
type ExplainNamed struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// ExplainDestination is where the connection goes. Resolved is set for a name in a zone of the gateway's DNS (issue
// #166): the zone's answer, empty (and still written) when the name has no A record there. Device is the configured
// device or WireGuard client that owns the destination address, given or resolved.
type ExplainDestination struct {
	IP       string         `json:"ip,omitempty"`
	Hostname string         `json:"hostname,omitempty"`
	Resolved *[]string      `json:"resolved,omitempty"`
	Device   *ExplainDevice `json:"device,omitempty"`
}

// ExplainAccess is whether the gateway forwards the traffic.
type ExplainAccess struct {
	Verdict string `json:"verdict"`
	Layer   string `json:"layer"`
	// Rule is the id of the access rule that decided, empty when none did.
	Rule string `json:"rule,omitempty"`
	// Reason says which entry or default decided.
	Reason string `json:"reason,omitempty"`
}

// ExplainForward is the port forward a forwarded connection takes (M35a).
type ExplainForward struct {
	ID       string                  `json:"id"`
	Name     string                  `json:"name,omitempty"`
	Entry    string                  `json:"entry"`
	TargetIP string                  `json:"target_ip,omitempty"`
	Port     int                     `json:"target_port"`
	Device   *ExplainNamed           `json:"device,omitempty"`
	Status   model.PortForwardStatus `json:"status"`
	// Note is no longer set (M35b, D43; the spec marks it deprecated).
	Note string `json:"note,omitempty"`
}

// ExplainFamily is the resolution of one family.
type ExplainFamily struct {
	Family string `json:"family"`
	// Tunnel names the tunnel of a tunnel-family entry: "client:<id>" or "link:<id>".
	Tunnel     string           `json:"tunnel,omitempty"`
	Winner     *model.FaultRef  `json:"winner,omitempty"`
	Overridden []model.FaultRef `json:"overridden,omitempty"`
}

// ExplainKernel is the classification as compiled: the fault id and the marks of its directions of the
// impairment winner, and the PMTU mirror table the MTU winner in icmp mode sends the traffic through
// (bits 17-19 of the mark, plan §3.3). Either part is absent when the traffic has no such winner.
type ExplainKernel struct {
	FaultID      int    `json:"fault_id,omitempty"`
	MarkUpload   string `json:"mark_upload,omitempty"`
	MarkDownload string `json:"mark_download,omitempty"`
	PMTUTable    int    `json:"pmtu_table,omitempty"`
	// Tunnels are the tunnel faults in the packet path of the traffic.
	Tunnels []ExplainTunnel `json:"tunnels,omitempty"`
}

// ExplainTunnel is a tunnel fault as compiled: the tunnel, its fault id and the endpoint its packets are found by.
type ExplainTunnel struct {
	Tunnel       string `json:"tunnel"`
	FaultID      int    `json:"fault_id"`
	Endpoint     string `json:"endpoint"`
	MarkDownload string `json:"mark_download,omitempty"`
}

// ExplainRoute is the route the kernel gives the packet.
type ExplainRoute struct {
	Table     int    `json:"table,omitempty"`
	Gateway   string `json:"gateway,omitempty"`
	Interface string `json:"interface,omitempty"`
	// Unreachable and Error are set when the kernel has no route.
	Unreachable bool   `json:"unreachable,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Explain resolves a traffic tuple over the snapshot of this moment (plan §2.4): the access verdict,
// the winning fault of each family with the faults it overrode, the fault id and marks the compiler
// gave the impairment winner, whether the connection is redirected into the service namespace and
// the route the kernel takes for it (an executor read: `ip route get`). It never changes anything.
func (e *Engine) Explain(ctx context.Context, q ExplainQuery) (*Explanation, error) {
	snap := e.Snapshot()
	if snap.Config == nil {
		return nil, ErrNoConfiguration
	}
	world, err := domain.NewWorld(snap.Config, snap.Overlays)
	if err != nil {
		return nil, err
	}
	out := &Explanation{Generation: int64(snap.Generation), Faults: []ExplainFamily{}}

	// who opens the connection
	sub := domain.Subject{}
	var state *DeviceState
	switch {
	case q.Device != "":
		id, ok := world.Index.Resolve(domain.KindDevice, q.Device)
		if !ok {
			for i := range snap.Devices {
				d := &snap.Devices[i]
				if strings.EqualFold(d.ID, q.Device) || strings.EqualFold(d.Name, q.Device) {
					id, ok = strings.ToLower(d.ID), true
					break
				}
			}
		}
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownDevice, q.Device)
		}
		sub.Device = id
	case q.Src.IsValid():
		if id, ok := snap.Identity.OwnerOf(q.Src); ok {
			sub.Device = strings.ToLower(id)
		}
	default:
		return nil, errors.New("engine: explain needs a device or a source address")
	}
	for i := range snap.Devices {
		if strings.EqualFold(snap.Devices[i].ID, sub.Device) && sub.Device != "" {
			state = &snap.Devices[i]
			break
		}
	}
	switch {
	case q.Src.IsValid():
		sub.IP = q.Src
	case sub.Device != "" && len(snap.Identity.Current[sub.Device]) > 0:
		// the most current claim, not the lowest address: an address the device had before stays mapped while it carries connections
		sub.IP = snap.Identity.Current[sub.Device][0]
	case state != nil && len(state.Addresses) > 0:
		sub.IP = state.Addresses[0]
	case sub.Device != "":
		if as := snap.Identity.Addresses[sub.Device]; len(as) > 0 {
			sub.IP = as[0]
		}
	}
	if state != nil {
		sub.Network = strings.ToLower(state.Network)
	}
	if sub.Network == "" && sub.IP.IsValid() {
		if n, ok := world.NetworkOf(sub.IP); ok {
			sub.Network = n
		}
	}
	if sub.IP.IsValid() {
		out.Source.IP = sub.IP.String()
	}
	if sub.Device != "" {
		name := sub.Device
		if d, ok := world.Index.Devices[sub.Device]; ok {
			name = d.Name
		} else if state != nil {
			name = state.Name
		}
		out.Source.Device = &ExplainDevice{ID: sub.Device, Name: name}
		if dns, ok := snap.DeviceDNS(sub.Device); ok {
			out.Source.Device.DNS = dns
		}
		for gid, g := range deref(snap.Config.Groups) {
			for _, m := range deref(g.Members) {
				if strings.EqualFold(m, sub.Device) {
					out.Source.Groups = append(out.Source.Groups, strings.ToLower(gid))
				}
			}
		}
		sort.Strings(out.Source.Groups)
	}
	if n, ok := world.Index.Networks[sub.Network]; ok && sub.Network != "" {
		out.Source.Network = &ExplainNamed{ID: sub.Network, Name: n.Name}
	}

	// where it goes
	query := domain.Query{Source: sub, Protocol: strings.ToLower(q.Protocol), Port: q.Port}
	var dstIP netip.Addr
	// noAnswer says why a name of a zone of the gateway's DNS has no address (NXDOMAIN or NODATA)
	var noAnswer string
	if a, err := netip.ParseAddr(q.Dst); err == nil && a.Is4() {
		dstIP = a
		query.DestIP = a
		out.Destination = &ExplainDestination{IP: a.String()}
		// the names the device got for the address from the gateway's DNS, which a hostname selector of a rule or a
		// fault matches (the DNS-derived sets hold them, plan §2.6)
		if sub.IP.IsValid() {
			if names := e.HostNames(sub.IP, a); len(names) > 0 {
				query.DestNames = names
				out.Destination.Hostname = names[0]
			}
		}
	} else if q.Dst != "" {
		name := strings.ToLower(strings.TrimSuffix(q.Dst, "."))
		query.DestNames = []string{name}
		// resolving the name is asked of the DNS proxy, so the DNS faults for it apply
		query.DNSName = name
		out.Destination = &ExplainDestination{Hostname: q.Dst}
		// a name of a zone of the gateway's DNS: the gateway is authoritative and knows the answer, so the traffic is
		// judged with the address the device gets (the first one the proxy answers); the name stays, so hostname selectors and DNS faults
		// still match it. A name outside every zone is not judged.
		dstIP, noAnswer = explainZoneName(snap, name, out.Destination)
		query.DestIP = dstIP
	}
	if dstIP.IsValid() && out.Destination != nil {
		out.Destination.Device = explainDestDevice(snap, world, dstIP)
	}

	// a forwarded connection: judged with the forward's target as responder, for the access rules and the
	// faults alike (M35b, D43)
	if fwd, ok := e.explainForwarded(snap, world, q, sub, dstIP, query.Protocol); ok {
		out.Forward = fwd.forward
		out.Access = fwd.access
		out.Faults, out.Kernel = explainFaults(snap, fwd.faults, fwd.device)
		if t := pmtuTableOf(snap, fwd.faults); t > 0 {
			if out.Kernel == nil {
				out.Kernel = &ExplainKernel{}
			}
			out.Kernel.PMTUTable = t
		}
		return out, nil
	}

	// the faults that apply; a time fault only where the kernel redirects the query to the NTP server: the gateway's own
	// address and what lies outside the segments of the source's network (compiler.NTPFaultRedirects). A server inside them
	// is switched directly and the fault does not reach it (the compiler warns). A destination that is a name is not judged.
	results := world.Resolve(query)
	if dstIP.IsValid() && !compiler.NTPFaultRedirects(snap.Bridges, snap.WireGuardInterfaces, sub.Network, dstIP) {
		kept := make([]domain.FamilyResult, 0, len(results))
		for _, r := range results {
			if r.Family != domain.FamilyTime {
				kept = append(kept, r)
			}
		}
		results = kept
	}

	// access: the control plane, the access rules, then the gateway's protection or the matrix
	if sub.IP.IsValid() && dstIP.IsValid() {
		facts := e.accessFacts(snap)
		// a time fault redirects UDP 123 to the gateway's own address of a network whose time service is off, too (Q3): the
		// redirect stands in front of the input chain, so the gateway's protection does not drop it
		if snap.Service != nil && q.Port == compiler.ServiceNTPPort && (query.Protocol == "" || query.Protocol == "udp") &&
			domain.Winner(results, domain.FamilyTime) != nil && !slices.Contains(facts.NTP, dstIP) {
			facts.NTP = append(facts.NTP, dstIP)
		}
		a := world.AccessDecision(query, facts)
		out.Access = ExplainAccess{Verdict: a.Verdict, Layer: a.Layer, Rule: a.Rule, Reason: a.Reason}
	} else {
		// without a source address or an address to go to there is nothing to judge: say what holds
		// for traffic that is not addressed to the gateway
		out.Access = ExplainAccess{Verdict: "allow", Layer: domain.AccessMatrix, Reason: "the traffic cannot be placed without a source and a destination address"}
		if noAnswer != "" {
			out.Access.Reason = noAnswer
		}
	}

	// faults: one entry per family that has candidates
	out.Faults, out.Kernel = explainFaults(snap, results, sub.Device)

	// the tunnel faults of the tunnels the traffic crosses (plan §2.2.1, §2.4: the tunnel family stacks with the
	// others): the tunnels of the source and of the destination, and the link a learned route leads into
	crossed := world.TunnelsCrossed(sub.IP, dstIP)
	var route *ExplainRoute
	if dstIP.IsValid() && sub.IP.IsValid() {
		var rerr error
		if route, rerr = e.explainRoute(ctx, snap, sub, dstIP); rerr != nil {
			return nil, rerr
		}
		out.Route = route
	}
	if route != nil && len(crossed) == 0 {
		for _, wg := range snap.WireGuardInterfaces {
			if wg.Name == route.Interface && wg.Kind == "link" {
				crossed = append(crossed, "link:"+strings.ToLower(wg.NetworkID))
			}
		}
	}
	for _, key := range crossed {
		r, ok := world.TunnelFaultOf(key)
		if !ok {
			continue
		}
		fam := ExplainFamily{Family: domain.FamilyTunnel, Tunnel: key}
		ref := r.Winner.Ref("")
		fam.Winner = &ref
		for _, o := range r.Overridden {
			fam.Overridden = append(fam.Overridden, o.Ref(o.Reason))
		}
		out.Faults = append(out.Faults, fam)
		base := string(r.Winner.Layer) + ":" + r.Winner.ID + ":" + r.Winner.Family
		for _, f := range snap.Faults {
			if f.Key == base && f.Tunnel != nil {
				if out.Kernel == nil {
					out.Kernel = &ExplainKernel{}
				}
				out.Kernel.Tunnels = append(out.Kernel.Tunnels, ExplainTunnel{Tunnel: key, FaultID: f.ID, Endpoint: f.Tunnel.Endpoint,
					MarkDownload: fmt.Sprintf("0x%08x", compiler.MarkOf(f.ID, compiler.Download))})
			}
		}
	}

	if t := pmtuTableOf(snap, results); t > 0 {
		if out.Kernel == nil {
			out.Kernel = &ExplainKernel{}
		}
		out.Kernel.PMTUTable = t
	}

	// the service namespace: DNS queries to the gateway's own address, and to any other resolver of a network
	// that redirects them (plan §2.6, `dns.redirect_hardcoded`)
	if snap.Service != nil && q.Port == 53 && (query.Protocol == "" || query.Protocol == "udp" || query.Protocol == "tcp") && dstIP.IsValid() {
		for _, g := range gatewayAddrs(snap) {
			if g == dstIP {
				out.Service = "dns_proxy"
			}
		}
		if out.Service == "" && redirectsDNS(snap, sub.Network, dstIP) {
			out.Service = "dns_proxy"
		}
	}
	// NTP: a query to the gateway's own address, to any server of a network that redirects them (`ntp.redirect_hardcoded`) and
	// the queries a time fault selects (plan §2.18; the redirect of a scope with a time fault does not depend on the network's
	// setting, Q3) are answered by the NTP server, unless something in front of the redirect stops them first
	if snap.Service != nil && out.Service == "" && dstIP.IsValid() && (query.Protocol == "" || query.Protocol == "udp") && !stoppedBeforeTheRedirect(out.Access) {
		if domain.Winner(results, domain.FamilyTime) != nil || (q.Port == compiler.ServiceNTPPort && redirectsNTP(snap, sub.Network, dstIP)) {
			out.Service = "ntp_server"
		}
	}
	// a TLS case that decides the connection: it is answered by the TLS responder (plan §2.8), unless something in front
	// of the redirect stops the connection first: an access rule (E11: access rules before redirects), the gateway's
	// protection or the guard of the management network. The access matrix is not asked: the answer comes from the gateway.
	if w := domain.Winner(results, domain.FamilyTLS); snap.Service != nil && out.Service == "" && w != nil && !stoppedBeforeTheRedirect(out.Access) {
		out.Service = "tls_responder"
		if w.TLS != nil && w.TLS.Case == model.TlsCaseCaseIntercept {
			// the responder hands the connection to the interception proxy (M22)
			out.Service = "tls_proxy"
		}
	}
	if out.Service == "" {
		out.Service = "none"
	}

	return out, nil
}

// explainZoneName answers a destination name from the zones of the gateway's DNS (issue #166) into dst.Resolved, in the
// order the DNS proxy writes the A records (a static entry's addresses as configured): the first one is what the device
// connects to, so it is what the traffic is judged with. Sorting them would judge another address than the one the
// device gets, for a static entry whose addresses an access rule treats differently. A name outside every zone gives no
// address and leaves dst as it is; a name of a zone without an A record gives no address and the reason why, in words.
func explainZoneName(snap *Snapshot, name string, dst *ExplainDestination) (netip.Addr, string) {
	zone, addrs, found := snap.DNS.Lookup(name)
	if zone == nil {
		return netip.Addr{}, ""
	}
	resolved := make([]string, 0, len(addrs))
	for _, a := range addrs {
		resolved = append(resolved, a.String())
	}
	dst.Resolved = &resolved
	switch {
	case len(addrs) > 0:
		return addrs[0], ""
	case found:
		return netip.Addr{}, fmt.Sprintf("%s has no A record in the zone %s (NODATA): the traffic cannot be placed without an address", name, zone.Domain)
	default:
		return netip.Addr{}, fmt.Sprintf("%s is not in the zone %s (NXDOMAIN): the traffic cannot be placed without an address", name, zone.Domain)
	}
}

// explainDestDevice is the configured device or WireGuard client that owns a destination address, nil for an address
// of nobody's, of a discovered device or of a probe.
func explainDestDevice(snap *Snapshot, world *domain.World, ip netip.Addr) *ExplainDevice {
	owner, ok := snap.Identity.OwnerOf(ip)
	if !ok {
		return nil
	}
	owner = strings.ToLower(owner)
	d, ok := world.Index.Devices[owner]
	if !ok || (d.Origin != domain.OriginConfigured && d.Origin != domain.OriginClient) {
		return nil
	}
	out := &ExplainDevice{ID: owner, Name: d.Name}
	if dns, ok := snap.DeviceDNS(owner); ok {
		out.DNS = dns
	}
	return out
}

// stoppedBeforeTheRedirect reports whether the verdict is a drop, reject or reset that stands in front of the redirect to the
// TLS responder in the forward chain: an access rule's, the gateway's protection of itself, or the management guard (which
// the matrix explanation reports with the management network in its reason).
func stoppedBeforeTheRedirect(a ExplainAccess) bool {
	if a.Verdict == "allow" {
		return false
	}
	return a.Layer != domain.AccessMatrix || strings.Contains(a.Reason, "management")
}

// explainRoute asks the kernel for the route of the traffic (`ip route get`, through the policy rules and table
// 100, plan §2.2); nil when it cannot be asked.
func (e *Engine) explainRoute(ctx context.Context, snap *Snapshot, sub domain.Subject, dst netip.Addr) (*ExplainRoute, error) {
	iif := ""
	if sub.Network != "" {
		iif = interfaceOfNetwork(snap, sub.Network)
	}
	ans, err := e.RouteFor(ctx, dst.String(), sub.IP.String(), iif)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		e.cfg.Log.Warn("cannot read the route for explain", "dst", dst, "error", err)
		return nil, nil
	}
	r := &ExplainRoute{Gateway: ans.Gateway, Interface: ans.Interface, Unreachable: ans.Unreachable, Error: ans.Error}
	switch ans.Table {
	case "", "main":
		r.Table = 254
	default:
		if n, err := strconv.Atoi(ans.Table); err == nil {
			r.Table = n
		}
	}
	return r, nil
}

func deref[T any](p *T) T {
	var z T
	if p != nil {
		z = *p
	}
	return z
}

// explainFaults lists the resolved families (one entry per family that has candidates) and the kernel's
// classification of the impairment winner: its fault id and the marks of its two directions, upload being what
// the device sends (for a forwarded connection too, D43).
func explainFaults(snap *Snapshot, results []domain.FamilyResult, device string) ([]ExplainFamily, *ExplainKernel) {
	fams := []ExplainFamily{}
	var kernel *ExplainKernel
	for _, r := range results {
		fam := ExplainFamily{Family: r.Family}
		if r.Winner != nil {
			ref := r.Winner.Ref("")
			fam.Winner = &ref
		}
		for _, o := range r.Overridden {
			fam.Overridden = append(fam.Overridden, o.Ref(o.Reason))
		}
		fams = append(fams, fam)
	}
	if w := domain.Winner(results, domain.FamilyImpairment); w != nil {
		if f, ok := faultOf(snap, *w, device); ok {
			kernel = &ExplainKernel{FaultID: f.ID,
				MarkUpload:   fmt.Sprintf("0x%08x", compiler.MarkOf(f.ID, compiler.Upload)),
				MarkDownload: fmt.Sprintf("0x%08x", compiler.MarkOf(f.ID, compiler.Download))}
		}
	}
	return fams, kernel
}

// pmtuTableOf is the routing table of the PMTU fault that wins the mtu family, 0 when none does.
func pmtuTableOf(snap *Snapshot, results []domain.FamilyResult) int {
	w := domain.Winner(results, domain.FamilyMTU)
	if w == nil {
		return 0
	}
	key := string(w.Layer) + ":" + w.ID + ":" + w.Family
	t := 0
	for _, f := range snap.PMTU {
		if f.Key == key && f.Index > 0 {
			t = f.Index
		}
	}
	return t
}

// faultOf finds the fault id the compiler gave a winning candidate: the id of the candidate itself,
// or the one of its device when it has an id per device (a rate, a queue limit or keep order).
func faultOf(snap *Snapshot, c domain.Candidate, device string) (compiler.Fault, bool) {
	base := string(c.Layer) + ":" + c.ID + ":" + c.Family
	for _, f := range snap.Faults {
		if f.Key == base || (device != "" && f.Key == base+"@"+device) || f.Key == base+"@shared" {
			return f, true
		}
	}
	return compiler.Fault{}, false
}

func gatewayAddrs(snap *Snapshot) []netip.Addr {
	var out []netip.Addr
	for _, b := range snap.Bridges {
		out = append(out, b.Address.Addr())
	}
	for _, w := range snap.WireGuardInterfaces {
		out = append(out, w.Address.Addr())
	}
	return out
}

// ntpGatewayAddrs are the gateway addresses the NTP server answers on: the networks whose time service is on, and the
// WireGuard networks. Without a service namespace there is no server and no redirect to it.
func ntpGatewayAddrs(snap *Snapshot) []netip.Addr {
	if snap.Service == nil {
		return nil
	}
	var out []netip.Addr
	for _, b := range snap.Bridges {
		if b.NTP {
			out = append(out, b.Address.Addr())
		}
	}
	for _, w := range snap.WireGuardInterfaces {
		out = append(out, w.Address.Addr())
	}
	return out
}

// interfaceOfNetwork is the interface traffic from a network arrives on.
func interfaceOfNetwork(snap *Snapshot, network string) string {
	for _, b := range snap.Bridges {
		if strings.EqualFold(b.NetworkID, network) {
			return b.Name
		}
	}
	for _, w := range snap.WireGuardInterfaces {
		if strings.EqualFold(w.NetworkID, network) {
			return w.Name
		}
	}
	return ""
}

func (e *Engine) accessFacts(snap *Snapshot) domain.AccessFacts {
	// the management network is what the kernel matches (P31-AUDIT-01): the allowed sources, and in the
	// three-port topology the guard also drops the management interface's subnet
	f := domain.AccessFacts{Gateway: gatewayAddrs(snap), NTP: ntpGatewayAddrs(snap), Management: append([]netip.Prefix(nil), snap.Management.Sources...), UIPort: snap.Management.UIPort}
	// two-port: the management network lies behind the uplink interface
	f.TwoPort = snap.Applied != nil && snap.Management.Name != "" && snap.Management.Name == snap.Applied.Uplink.Name
	if !f.TwoPort {
		f.ManagementSubnet = snap.Management.Subnet
	}
	return f
}

type explainedForward struct {
	forward *ExplainForward
	access  ExplainAccess
	// faults are the families that apply to the connection (impairment and mtu, domain.ForwardedFaults),
	// device the device that is its responder; both empty for an inactive forward.
	faults []domain.FamilyResult
	device string
}

// explainForwarded explains a forwarded connection (M35a): from a source that is no device to the current
// address of an entry side, on an external port of an enabled forward. The access rules and the faults judge
// it with the forward's target as responder (plan §2.4, M35b, D43). ok is false for any other traffic.
func (e *Engine) explainForwarded(snap *Snapshot, world *domain.World, q ExplainQuery, sub domain.Subject, dst netip.Addr, proto string) (explainedForward, bool) {
	if q.Device != "" || sub.Device != "" || !sub.IP.IsValid() || !dst.IsValid() || q.Port == 0 || (proto != "tcp" && proto != "udp") {
		return explainedForward{}, false
	}
	facts, entry := forwardFacts(snap, snap.Config)
	side := ""
	for _, s := range []string{domain.EntryUplink, domain.EntryManagement} {
		if a, ok := entry[s]; ok && a == dst && side == "" {
			side = s
		}
	}
	if side == "" {
		return explainedForward{}, false
	}
	f, ok := domain.MatchForward(domain.Forwards(snap.Config), side, proto, q.Port)
	if !ok {
		return explainedForward{}, false
	}
	st := world.Index.ForwardStatus(f, facts)
	out := &ExplainForward{ID: f.ID, Name: f.Name, Entry: f.Entry, Port: f.TargetPortOf(q.Port),
		Status: model.PortForwardStatus{State: model.PortForwardStatusStateActive}}
	if st.Target.IsValid() {
		out.TargetIP = st.Target.String()
		out.Status.TargetAddress = &out.TargetIP
	}
	owner := f.Device
	if owner == "" && st.Target.IsValid() {
		owner, _ = snap.Identity.OwnerOf(st.Target)
		owner = strings.ToLower(owner)
	}
	if owner != "" {
		out.Device = &ExplainNamed{ID: owner, Name: world.Index.NameOf(domain.KindDevice, owner)}
	}
	if !st.Active {
		reason := model.PortForwardStatusReason(st.Reason)
		msg := st.Message
		out.Status = model.PortForwardStatus{State: model.PortForwardStatusStateInactive, Reason: &reason, Message: &msg, TargetAddress: out.Status.TargetAddress}
		return explainedForward{forward: out, access: ExplainAccess{Verdict: "drop", Layer: domain.AccessGatewayProtection,
			Reason: "the port forward is " + msg + "; nothing is forwarded, and the gateway does not answer the port itself"}}, true
	}
	fq := domain.ForwardedQuery{Forward: f, Target: st.Target, Network: st.Network, Device: owner, Peer: sub.IP, Protocol: proto, Port: q.Port}
	af := e.accessFacts(snap)
	a := world.ForwardedDecision(fq, af)
	faults := world.ForwardedFaults(fq, af)
	return explainedForward{forward: out, access: ExplainAccess{Verdict: a.Verdict, Layer: a.Layer, Rule: a.Rule, Reason: a.Reason},
		faults: faults, device: owner}, true
}

// redirectsNTP reports whether the network of the source sends NTP to the server for the address: the address is the
// network's gateway (its time service is on, or it is a WireGuard network), or the network redirects hardcoded servers and
// the address lies outside its own segments, as for DNS (redirectsDNS).
func redirectsNTP(snap *Snapshot, network string, dst netip.Addr) bool {
	for _, b := range snap.Bridges {
		if !strings.EqualFold(b.NetworkID, network) {
			continue
		}
		if b.NTP && b.Address.Addr() == dst {
			return true
		}
		if !b.RedirectNTP || b.Address.Masked().Contains(dst) {
			return false
		}
		for _, r := range b.Routes {
			if p, err := netip.ParsePrefix(r); err == nil && p.Contains(dst) {
				return false
			}
		}
		return true
	}
	for _, w := range snap.WireGuardInterfaces {
		if strings.EqualFold(w.NetworkID, network) && w.Address.Addr() == dst {
			return true
		}
	}
	return false
}

// redirectsDNS reports whether the network of the source redirects DNS to the proxy for a resolver at this address:
// the network asks for it and the address lies outside its own segments (the network and the networks behind its
// routers), which are switched or routed back out of the bridge and never redirected.
func redirectsDNS(snap *Snapshot, network string, dst netip.Addr) bool {
	for _, b := range snap.Bridges {
		if !strings.EqualFold(b.NetworkID, network) || !b.RedirectDNS {
			continue
		}
		if b.Address.Masked().Contains(dst) {
			return false
		}
		for _, r := range b.Routes {
			if p, err := netip.ParsePrefix(r); err == nil && p.Contains(dst) {
				return false
			}
		}
		return true
	}
	return false
}

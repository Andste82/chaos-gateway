package api

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/kea"
	"github.com/Andste82/chaos-gateway/internal/model"
)

type deviceView struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Origin   string         `json:"origin"`
	Network  string         `json:"network,omitempty"`
	Config   *model.Device  `json:"config,omitempty"`
	Groups   []string       `json:"groups,omitempty"`
	Observed deviceObserved `json:"observed"`
	// Effective is the winning fault of each family for the device's traffic without a destination,
	// Overlays the overlays among the candidates (winning or overridden); both only for the active
	// revision, since overlays act on what runs.
	Effective []model.FaultRef `json:"effective,omitempty"`
	Overlays  []string         `json:"overlays,omitempty"`
	// DNS is the device's name in the gateway's DNS as the DNS proxy answers it now (issue #166): configured
	// devices and WireGuard clients of the active revision only, since it is the running state.
	DNS *model.DeviceDns `json:"dns,omitempty"`
}

type deviceObserved struct {
	Addresses []string         `json:"addresses,omitempty"`
	Lease     *model.DhcpLease `json:"lease,omitempty"`
	LastSeen  *time.Time       `json:"last_seen,omitempty"`
	MACs      []string         `json:"macs,omitempty"`
	Online    bool             `json:"online"`
	Sources   []string         `json:"sources,omitempty"`
	WireGuard gin.H            `json:"wireguard,omitempty"`
	// the traffic is left out while it is unknown (no conntrack read yet, or the last one failed); a
	// device that moves nothing has 0 (issue #79)
	UploadBps   *int64 `json:"upload_bps,omitempty"`
	DownloadBps *int64 `json:"download_bps,omitempty"`
	FlowsActive *int   `json:"flows_active,omitempty"`
}

func observedOf(st *engine.DeviceState, peer *engine.PeerStatus) deviceObserved {
	o := deviceObserved{}
	if st != nil {
		for _, a := range st.Addresses {
			o.Addresses = append(o.Addresses, a.String())
		}
		o.Lease, o.MACs, o.Online, o.Sources = st.Lease, st.MACs, st.Online, st.Sources
		if st.TrafficKnown {
			up, down, flows := st.UploadBps, st.DownloadBps, st.FlowsActive
			o.UploadBps, o.DownloadBps, o.FlowsActive = &up, &down, &flows
		}
		if !st.LastSeen.IsZero() {
			t := st.LastSeen.UTC()
			o.LastSeen = &t
		}
	}
	if peer != nil {
		o.WireGuard = peerStatus(*peer, nil)
		o.Online = o.Online || peer.Online
	}
	return o
}

// deviceViews joins the configuration's devices (configured, WireGuard clients, probes) with what the
// gateway observes, and adds the discovered devices.
func (s *Server) deviceViews(cfg *model.Configuration, withDiscovered bool) []deviceView {
	snap := s.cfg.Engine.Snapshot()
	states := map[string]*engine.DeviceState{}
	for i := range snap.Devices {
		states[snap.Devices[i].ID] = &snap.Devices[i]
	}
	idx, _ := domain.BuildIndex(cfg)
	groups := map[string][]string{}
	if cfg.Groups != nil {
		for gid, g := range *cfg.Groups {
			if g.Members == nil {
				continue
			}
			for _, ref := range *g.Members {
				if did, ok := idx.Resolve(domain.KindDevice, ref); ok {
					groups[did] = append(groups[did], gid)
				}
			}
		}
	}
	var out []deviceView
	for did, d := range idx.Devices {
		v := deviceView{ID: did, Name: d.Name, Origin: string(d.Origin), Network: d.Network, Config: d.Device, Groups: groups[did]}
		var peer *engine.PeerStatus
		if p, ok := snap.WireGuard[did]; ok {
			peer = &p
		}
		v.Observed = observedOf(states[did], peer)
		sort.Strings(v.Groups)
		out = append(out, v)
	}
	if withDiscovered {
		for _, st := range snap.Devices {
			if st.Origin != model.DeviceOriginDiscovered {
				continue
			}
			if _, configured := idx.Devices[st.ID]; configured {
				continue
			}
			cp := st
			out = append(out, deviceView{ID: st.ID, Name: st.Name, Origin: "discovered", Network: st.Network, Observed: observedOf(&cp, nil)})
		}
	}
	if withDiscovered {
		// the active revision: the faults that act on each device, as GET /explain resolves them for
		// the device's traffic in general (plan §2.4)
		if world, err := domain.NewWorld(cfg, snap.Overlays); err == nil {
			for i := range out {
				out[i].Effective, out[i].Overlays = effectiveOf(world, snap, out[i], states[out[i].ID])
			}
		}
		for i := range out {
			if out[i].Origin == string(domain.OriginConfigured) || out[i].Origin == string(domain.OriginClient) {
				out[i].DNS, _ = snap.DeviceDNS(out[i].ID)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return sortKey(out[i].Name, out[i].ID) < sortKey(out[j].Name, out[j].ID) })
	return out
}

// effectiveOf resolves the faults of a device's traffic without a destination: the winner of each
// family, and the overlays that compete for it.
func effectiveOf(world *domain.World, snap *engine.Snapshot, d deviceView, st *engine.DeviceState) ([]model.FaultRef, []string) {
	sub := domain.Subject{Device: strings.ToLower(d.ID), Network: strings.ToLower(d.Network)}
	if st != nil && len(st.Addresses) > 0 {
		sub.IP = st.Addresses[0]
	} else if as := snap.Identity.Addresses[sub.Device]; len(as) > 0 {
		sub.IP = as[0]
	}
	if sub.Network == "" && sub.IP.IsValid() {
		if n, ok := world.NetworkOf(sub.IP); ok {
			sub.Network = n
		}
	}
	var eff []model.FaultRef
	var ovs []string
	seen := map[string]bool{}
	addOverlay := func(c domain.Candidate) {
		if c.Layer == domain.LayerOverlay && !seen[c.ID] {
			seen[c.ID] = true
			ovs = append(ovs, c.ID)
		}
	}
	for _, r := range world.Resolve(domain.Query{Source: sub}) {
		if r.Winner != nil {
			eff = append(eff, r.Winner.Ref(""))
			addOverlay(*r.Winner)
		}
		for _, o := range r.Overridden {
			addOverlay(o.Candidate)
		}
	}
	sort.Strings(ovs)
	return eff, ovs
}

// ListDevices implements GET /devices.
func (s *Server) ListDevices(c *gin.Context, params model.ListDevicesParams) {
	v, ok := s.viewOf(c, params.Revision)
	if !ok {
		return
	}
	all := s.deviceViews(v.cfg, v.active)
	netID := ""
	if params.Network != nil {
		id, _, found := findNetwork(v.cfg, *params.Network)
		if !found {
			s.write(c, notFound("network", *params.Network))
			return
		}
		netID = id
	}
	var filtered []deviceView
	for _, d := range all {
		if netID != "" && d.Network != netID {
			continue
		}
		if params.Origin != nil && string(*params.Origin) != d.Origin {
			continue
		}
		if params.Online != nil && *params.Online != d.Observed.Online {
			continue
		}
		filtered = append(filtered, d)
	}
	items, next, err := page(filtered, func(d deviceView) string { return sortKey(d.Name, d.ID) }, params.Cursor, params.Limit)
	if err != nil {
		s.write(c, newProblem(model.ErrorCodeBadRequest, "%v", err))
		return
	}
	c.JSON(200, listBody(items, next))
}

func findDevice(views []deviceView, ref string) (deviceView, bool) {
	lower := strings.ToLower(ref)
	for _, d := range views {
		if strings.ToLower(d.ID) == lower {
			return d, true
		}
	}
	for _, d := range views {
		if strings.EqualFold(d.Name, ref) {
			return d, true
		}
	}
	return deviceView{}, false
}

// GetDevice implements GET /devices/{deviceId}.
func (s *Server) GetDevice(c *gin.Context, deviceId model.DeviceId, params model.GetDeviceParams) {
	v, ok := s.viewOf(c, params.Revision)
	if !ok {
		return
	}
	d, found := findDevice(s.deviceViews(v.cfg, v.active), deviceId)
	if !found {
		s.write(c, notFound("device", deviceId))
		return
	}
	c.JSON(200, d)
}

type leaseView struct {
	Device    string    `json:"device,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	Hostname  string    `json:"hostname,omitempty"`
	IP        string    `json:"ip"`
	MAC       string    `json:"mac"`
	Network   string    `json:"network"`
	State     string    `json:"state,omitempty"`
}

// ListLeases implements GET /networks/{networkId}/leases.
func (s *Server) ListLeases(c *gin.Context, networkId model.NetworkId, params model.ListLeasesParams) {
	_, cfg, ok := s.configAt(c, nil)
	if !ok {
		return
	}
	id, n, found := findNetwork(cfg, networkId)
	if !found {
		s.write(c, notFound("network", networkId))
		return
	}
	if _, typ := networkName(n); typ != "lan" {
		s.write(c, newProblem(model.ErrorCodeNotFound, "WireGuard networks have no DHCP"))
		return
	}
	snap := s.cfg.Engine.Snapshot()
	deviceOf := map[string]string{} // lease address → device
	for _, st := range snap.Devices {
		if st.Lease != nil {
			deviceOf[st.Lease.Ip] = st.ID
		}
	}
	var all []leaseView
	for _, l := range snap.Leases {
		if l.Network.String() != id {
			continue
		}
		lv := leaseView{ExpiresAt: l.ExpiresAt.UTC(), IP: l.Ip, MAC: l.Mac, Network: id, Device: deviceOf[l.Ip]}
		if l.Hostname != nil {
			lv.Hostname = *l.Hostname
		}
		if l.State != nil {
			lv.State = string(*l.State)
		}
		all = append(all, lv)
	}
	sort.Slice(all, func(i, j int) bool {
		a, _ := netip.ParseAddr(all[i].IP)
		b, _ := netip.ParseAddr(all[j].IP)
		return a.Less(b)
	})
	items, next, err := page(all, func(l leaseView) string {
		a, _ := netip.ParseAddr(l.IP)
		b := a.As4()
		return string(b[:])
	}, params.Cursor, params.Limit)
	if err != nil {
		s.write(c, newProblem(model.ErrorCodeBadRequest, "%v", err))
		return
	}
	c.JSON(200, listBody(items, next))
}

type flowView struct {
	Device   string   `json:"device,omitempty"`
	Download *traffic `json:"download,omitempty"`
	DPort    int      `json:"dport,omitempty"`
	Dst      string   `json:"dst"`
	// DstHostname is a name the DNS proxy returned for Dst to the device that opened the flow, as far as a
	// hostname selector of a rule or a fault selects it (the DNS-derived sets hold those, plan §2.6).
	DstHostname string     `json:"dst_hostname,omitempty"`
	Forwarded   bool       `json:"forwarded,omitempty"`
	ID          string     `json:"id"`
	NatSrc      string     `json:"nat_src,omitempty"`
	Network     string     `json:"network,omitempty"`
	Protocol    string     `json:"protocol"`
	Service     string     `json:"service,omitempty"`
	SPort       int        `json:"sport,omitempty"`
	Src         string     `json:"src"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	State       string     `json:"state,omitempty"`
	Upload      *traffic   `json:"upload,omitempty"`
}

type traffic struct {
	Bytes   int64 `json:"bytes"`
	Packets int64 `json:"packets"`
}

func trafficOf(t engine.Traffic) *traffic {
	if t.Bytes == 0 && t.Packets == 0 {
		return nil
	}
	return &traffic{Bytes: t.Bytes, Packets: t.Packets}
}

// flowPageTTL is how long the pages after the first of a GET /flows listing may use the read that made the first page.
const flowPageTTL = 5 * time.Second

// flowReadCache holds the last conntrack read of GET /flows. A listing is paged by cursor and a client that wants all of it asks
// for every page in turn (the web app does, every few seconds, for each open screen): the first page reads the conntrack table,
// the pages after it, which carry a cursor, take that read for a few seconds, so that the whole listing is one read and a
// connection cannot show up or vanish between two of its pages. A request without a cursor always reads.
type flowReadCache struct {
	mu    sync.Mutex
	at    time.Time
	flows []engine.Flow
}

func (fc *flowReadCache) get(ctx context.Context, now time.Time, continued bool, read func(context.Context) ([]engine.Flow, error)) ([]engine.Flow, error) {
	if continued {
		fc.mu.Lock()
		flows, at := fc.flows, fc.at
		fc.mu.Unlock()
		if flows != nil && now.Sub(at) >= 0 && now.Sub(at) < flowPageTTL {
			return flows, nil
		}
	}
	flows, err := read(ctx)
	if err != nil {
		return nil, err
	}
	if flows == nil {
		flows = []engine.Flow{}
	}
	fc.mu.Lock()
	fc.at, fc.flows = now, flows
	fc.mu.Unlock()
	return flows, nil
}

// ListFlows implements GET /flows: the tracked connections of the test networks, with their devices.
func (s *Server) ListFlows(c *gin.Context, params model.ListFlowsParams) {
	_, cfg, ok := s.configAt(c, nil)
	if !ok {
		return
	}
	wantDevice, wantNet := "", ""
	if params.Device != nil {
		d, found := findDevice(s.deviceViews(cfg, true), *params.Device)
		if !found {
			s.write(c, notFound("device", *params.Device))
			return
		}
		wantDevice = d.ID
	}
	if params.Network != nil {
		id, _, found := findNetwork(cfg, *params.Network)
		if !found {
			s.write(c, notFound("network", *params.Network))
			return
		}
		wantNet = id
	}
	flows, err := s.flowRead.get(contextOf(c), s.clk.Now(), params.Cursor != nil && *params.Cursor != "", s.cfg.Engine.Flows)
	if err != nil {
		s.write(c, newProblem(model.ErrorCodeUnavailable, "cannot read the connections: %v", firstLine(err.Error())))
		return
	}
	var all []flowView
	for _, f := range flows {
		if (wantDevice != "" && f.Device != wantDevice) || (wantNet != "" && f.Network != wantNet) {
			continue
		}
		fv := flowView{Device: f.Device, DPort: f.DPort, Dst: f.Dst.String(), ID: f.ID, Network: f.Network, Protocol: f.Protocol, Service: f.Service, SPort: f.SPort, Forwarded: f.Forwarded,
			Src: f.Src.String(), State: f.State, Upload: trafficOf(f.Upload), Download: trafficOf(f.Download)}
		if f.NatSrc.IsValid() {
			fv.NatSrc = f.NatSrc.String()
		}
		if names := s.hostNames(f.Src, f.Dst); len(names) > 0 {
			fv.DstHostname = names[0]
		}
		if !f.StartedAt.IsZero() {
			fv.StartedAt = &f.StartedAt
		}
		all = append(all, fv)
	}
	items, next, perr := page(all, func(f flowView) string { return f.ID }, params.Cursor, params.Limit)
	if perr != nil {
		s.write(c, newProblem(model.ErrorCodeBadRequest, "%v", perr))
		return
	}
	c.JSON(200, listBody(items, next))
}

// PostLeaseEvent implements POST /internal/dhcp/lease-events: Kea's run_script hook reports a lease.
func (s *Server) PostLeaseEvent(c *gin.Context) {
	var body struct {
		ClientID      string `json:"client_id"`
		Event         string `json:"event"`
		Hostname      string `json:"hostname"`
		IP            string `json:"ip"`
		MAC           string `json:"mac"`
		SubnetID      int    `json:"subnet_id"`
		ValidLifetime int    `json:"valid_lifetime"`
	}
	if p := decodeJSON(c, &body); p != nil {
		s.write(c, p)
		return
	}
	if p := requireFields(map[string]bool{"event": body.Event != "", "ip": body.IP != "", "mac": body.MAC != "", "subnet_id": body.SubnetID > 0}); p != nil {
		s.write(c, p)
		return
	}
	ip, err := netip.ParseAddr(body.IP)
	if _, merr := net.ParseMAC(body.MAC); merr != nil || len(body.Hostname) > 253 || err != nil || !ip.Is4() || !model.KeaLeaseEventEvent(body.Event).Valid() {
		errs := []model.ValidationError{{Path: "/ip", Code: "invalid", Message: "event and ip must be a Kea hook event and an IPv4 address"}}
		s.write(c, newProblem(model.ErrorCodeValidationFailed, "the lease event is not valid").with(func(b *model.Problem) { b.Errors = &errs }))
		return
	}
	s.cfg.Engine.LeaseEvent(kea.Event{Name: body.Event, IP: ip, MAC: strings.ToLower(body.MAC), ClientID: body.ClientID, Hostname: body.Hostname,
		SubnetID: body.SubnetID, ValidLifetime: body.ValidLifetime})
	c.Status(http.StatusNoContent)
}

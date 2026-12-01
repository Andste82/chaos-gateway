package domain

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/schema"
)

// This file is the gateway's own DNS names (issue #166, plan §2.6): a network with `dns.domain` is a
// zone the DNS proxy answers for every client, with `gw.<domain>` for the gateway, a name for every
// configured device and WireGuard client in it, and the static entries under the domain. The plan is
// built from the configuration and the identity (which address a device has now), so a device's name
// follows its address without an apply.

// The status of a device's DNS name (DeviceDNS.Status, `DeviceDns.status` in the spec).
const (
	DNSResolves       = "resolves"
	DNSNoDomain       = "no_domain"
	DNSNoLabel        = "no_label"
	DNSNoAddress      = "no_address"
	DNSOutsideNetwork = "outside_network"
	DNSTaken          = "taken"
	DNSShadowed       = "shadowed"
)

// dnsGatewayLabel is the label of the gateway's own name in every zone: gw.<domain>.
const dnsGatewayLabel = "gw"

// maxDNSLabel is the longest DNS label (RFC 1035).
const maxDNSLabel = 63

// DNSLabel derives a DNS label from a device name: lower case (ASCII), every character outside a-z and
// 0-9 becomes `-`, runs of `-` collapse to one, a leading or trailing `-` is removed, and the label is
// cut at 63 characters (and a `-` the cut leaves at the end is removed too). A name without a letter or
// a digit gives "": such a device has no DNS name (status no_label).
func DNSLabel(name string) string {
	var b strings.Builder
	dash := false
	// bytes, not runes: every byte of a multi-byte character is outside a-z0-9 and becomes the same `-`
	for i := 0; i < len(name); i++ {
		c := name[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteByte(c)
			continue
		}
		dash = true
	}
	s := b.String()
	if len(s) > maxDNSLabel {
		s = strings.TrimRight(s[:maxDNSLabel], "-")
	}
	return s
}

// DeviceDNSLabel returns the label of a member of the device namespace: a configured device's
// `dns_name`, else the label derived from its name (derived is then true). A WireGuard client has no
// `dns_name`: its label is always derived from its name.
func DeviceDNSLabel(d *DeviceInfo) (label string, derived bool) {
	if d.Device != nil && d.Device.DnsName != nil && *d.Device.DnsName != "" {
		return strings.ToLower(*d.Device.DnsName), false
	}
	return DNSLabel(d.Name), true
}

// NetworkDomain returns a network's `dns.domain`, or "" when it has none.
func NetworkDomain(n *NetInfo) string {
	var d *string
	switch {
	case n.Lan != nil && n.Lan.Dns != nil:
		d = n.Lan.Dns.Domain
	case n.WG != nil && n.WG.Dns != nil:
		d = n.WG.Dns.Domain
	}
	if d == nil {
		return ""
	}
	return normalDNSName(*d)
}

// networkStaticEntries returns the static DNS entries of a network, LAN or WireGuard.
func networkStaticEntries(n *NetInfo) []model.DnsStaticEntry {
	switch {
	case n.Lan != nil && n.Lan.Dns != nil:
		return deref(n.Lan.Dns.StaticEntries)
	case n.WG != nil && n.WG.Dns != nil:
		return deref(n.WG.Dns.StaticEntries)
	}
	return nil
}

// NetworkRange returns the prefixes an address must lie in to be published in the network's zone: the
// prefixes that belong to the network everywhere else (prefixesOf: its subnet, a local network's
// downstream routes, a hub's client networks, a link's routes), so a device the gateway places in the
// network, behind a router in it included, is named there.
func NetworkRange(n *NetInfo) []netip.Prefix {
	return prefixesOf(n)
}

// networkOfAddr returns the network an address belongs to, as World.NetworkOf decides it: the one whose
// prefix contains it most specifically, the lowest UUID on a tie.
func networkOfAddr(idx *Index, a netip.Addr) (string, bool) {
	best, bits := "", -1
	for _, id := range sortedKeys(idx.Networks) {
		for _, p := range prefixesOf(idx.Networks[id]) {
			if p.Contains(a) && p.Bits() > bits {
				best, bits = id, p.Bits()
			}
		}
	}
	return best, bits >= 0
}

// DNSPlacement maps every configured device without a `network` to the network it is named in
// (device UUID → network UUID): the network of its most current address that lies in one
// (Identity.Current: a lease before a neighbor entry, a confirmed entry before one that lingers, the newer
// one first). A device that moves to another network is named there with the observation that sees it
// there, even while an entry of its old address lingers. A device without such an address is not in the
// map (status no_domain). This is the observed map DNSNames and DNSNameWarnings take.
func DNSPlacement(cfg *model.Configuration, id Identity) map[string]string {
	idx, _ := BuildIndex(cfg)
	out := map[string]string{}
	for _, did := range sortedKeys(idx.Devices) {
		d := idx.Devices[did]
		if d.Origin != OriginConfigured || d.Network != "" {
			continue
		}
		for _, a := range id.Current[did] {
			if nid, ok := networkOfAddr(idx, a); ok {
				out[did] = nid
				break
			}
		}
	}
	return out
}

func inRange(r []netip.Prefix, a netip.Addr) bool {
	for _, p := range r {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// reservedTopLevel are the top-level domains a network's domain must not be or lie under, with the
// reason.
var reservedTopLevel = map[string]string{
	"local":     "local is the domain of multicast DNS (RFC 6762): its names never reach a DNS server",
	"localhost": "localhost names the host itself (RFC 6761)",
	"invalid":   "invalid is reserved to never resolve (RFC 6761)",
	"onion":     "onion is the domain of Tor's hidden services (RFC 7686)",
	"alt":       "alt is reserved for names outside the DNS (RFC 9476)",
	"arpa":      "arpa is the infrastructure domain, the zone of the reverse names (PTR) among it; only home.arpa is for home networks (RFC 8375)",
}

// ReservedDomain reports whether a domain may not be a network's domain, and why: it is or lies under
// local, localhost, invalid, onion, alt or arpa (home.arpa and its subdomains are allowed), or its last
// label is all digits (it looks like an IP address, and RFC 1123/3696 rule out numeric top-level labels).
func ReservedDomain(d string) (reason string, reserved bool) {
	d = normalDNSName(d)
	if d == "home.arpa" || strings.HasSuffix(d, ".home.arpa") {
		return "", false
	}
	tld := d[strings.LastIndexByte(d, '.')+1:]
	if r, ok := reservedTopLevel[tld]; ok {
		return r, true
	}
	if tld != "" && strings.Trim(tld, "0123456789") == "" {
		return fmt.Sprintf("the last label %s is all digits: the domain looks like an IP address, and a top-level label is never numeric (RFC 1123, RFC 3696)", tld), true
	}
	return "", false
}

// PrivateDomain reports whether a domain lies in a namespace that is meant for private use and never
// delegated: .internal (ICANN 2024), .test (RFC 6761) or home.arpa (RFC 8375).
func PrivateDomain(d string) bool {
	d = normalDNSName(d)
	for _, p := range []string{"internal", "test", "home.arpa"} {
		if InDomain(d, p) {
			return true
		}
	}
	return false
}

// TopLevelDomain reports whether a domain is a single label other than internal and test: the gateway
// then answers every name under that top-level domain itself.
func TopLevelDomain(d string) bool {
	d = normalDNSName(d)
	return d != "" && !strings.Contains(d, ".") && d != "internal" && d != "test"
}

// InDomain reports whether name is domain or lies under it. Both must be lower case.
func InDomain(name, domain string) bool {
	return name == domain || strings.HasSuffix(name, "."+domain)
}

// normalDNSName lower-cases a name and removes a trailing dot: the form every comparison of names uses.
func normalDNSName(s string) string {
	return strings.TrimSuffix(strings.ToLower(s), ".")
}

// ---- the plan -----------------------------------------------------------------------------

// DeviceDNS is the DNS name of a configured device or a WireGuard client (`DeviceDns` in the spec).
type DeviceDNS struct {
	// Label is the device's label (`dns_name` or derived), "" with status no_label.
	Label string
	// Derived is true when the label is derived from the name.
	Derived bool
	// Network is the network whose domain applies: the configured one, else the one the device is
	// observed in ("" when neither is known).
	Network string
	// FQDN is <label>.<domain>, "" while the network has no domain.
	FQDN string
	// Address is the address the name stands for, when one was found.
	Address netip.Addr
	// Status is one of the DNS* status constants.
	Status string
	// TakenBy is the device that has the name when Status is taken; "" when the gateway's gw has it.
	TakenBy string
}

// DNSZone is one network's domain with its records.
type DNSZone struct {
	Domain  string
	Network string
	// Gateway is the gateway's address in the network (the record gw.<domain>).
	Gateway netip.Addr
	// Records are the names of the zone, lower case and sorted by name: the static entries under the
	// domain (the apex included), gw.<domain> and the devices.
	Records []model.DnsStaticEntry
}

// DNSReverse is one PTR record: the name of an address.
type DNSReverse struct {
	Address netip.Addr
	Name    string
}

// DNSPlan is what the DNS proxy answers for the gateway's own names. Zones are sorted by domain and
// Reverse by address; Devices holds every configured device and WireGuard client by UUID.
type DNSPlan struct {
	Zones   []DNSZone
	Reverse []DNSReverse
	Devices map[string]DeviceDNS
}

// Lookup answers a name from the zones as the DNS proxy does. zone is the zone the name lies in (nil
// when it is outside every zone: the proxy forwards it). found reports that the name exists in the zone:
// it has a record, it is the apex, or it is an empty non-terminal (an ancestor of a record); addrs are its
// A records, empty for a name that exists without one (NODATA). A name in a zone that is not found is
// NXDOMAIN.
func (p DNSPlan) Lookup(name string) (zone *DNSZone, addrs []netip.Addr, found bool) {
	name = normalDNSName(name)
	for i := range p.Zones {
		z := &p.Zones[i]
		if InDomain(name, z.Domain) && (zone == nil || len(z.Domain) > len(zone.Domain)) {
			zone = z
		}
	}
	if zone == nil {
		return nil, nil, false
	}
	found = name == zone.Domain
	for _, r := range zone.Records {
		switch {
		case r.Name == name:
			for _, s := range r.Addresses {
				if a, ok := parseAddr(s); ok {
					addrs = append(addrs, a)
				}
			}
			return zone, addrs, true
		case strings.HasSuffix(r.Name, "."+name):
			found = true // an empty non-terminal, unless the name has a record of its own
		}
	}
	return zone, nil, found
}

// zoneIndex finds the zone of a name among the domains of a configuration. Duplicate domains (refused
// by Validate) keep the network with the lowest UUID, and nested domains (refused too) the longest one,
// so a configuration that skipped the validation stays deterministic.
type zoneIndex struct {
	domains []string            // sorted
	owner   map[string]string   // domain → network UUID
	nets    map[string]*NetInfo // network UUID → network
}

func newZoneIndex(idx *Index) zoneIndex {
	z := zoneIndex{owner: map[string]string{}, nets: idx.Networks}
	for _, id := range sortedKeys(idx.Networks) {
		d := NetworkDomain(idx.Networks[id])
		if d == "" {
			continue
		}
		if _, dup := z.owner[d]; dup {
			continue
		}
		z.owner[d] = id
		z.domains = append(z.domains, d)
	}
	sort.Strings(z.domains)
	return z
}

// of returns the domain a lower-case name lies in, or "".
func (z zoneIndex) of(name string) string {
	best := ""
	for _, d := range z.domains {
		if InDomain(name, d) && len(d) > len(best) {
			best = d
		}
	}
	return best
}

// staticName is a device whose domain the configuration decides: a configured device with a
// `network`, or a WireGuard client (its hub).
type staticName struct {
	dev     *DeviceInfo
	network string
	domain  string // "" when the network has none
	label   string
	derived bool
}

// fqdn is the device's name, "" without a label or a domain.
func (s staticName) fqdn() string {
	if s.label == "" || s.domain == "" {
		return ""
	}
	return s.label + "." + s.domain
}

// path is where an error or a warning about the device's name goes: the `dns_name` when it is explicit,
// else the name it is derived from.
func (s staticName) path() string {
	return dnsNamePath(s.dev, s.derived)
}

func dnsNamePath(d *DeviceInfo, derived bool) string {
	if derived {
		return d.Path + "/name"
	}
	return d.Path + "/dns_name"
}

// staticNames returns the configured devices with a network and the WireGuard clients, by UUID. The
// configuration's references may be names or UUIDs.
func staticNames(idx *Index, zones zoneIndex) []staticName {
	var out []staticName
	for _, id := range sortedKeys(idx.Devices) {
		d := idx.Devices[id]
		var network string
		switch d.Origin {
		case OriginConfigured:
			if d.Network == "" {
				continue
			}
			nid, ok := idx.Resolve(KindNetwork, d.Network)
			if !ok {
				continue
			}
			network = nid
		case OriginClient:
			network = d.Network
		default:
			continue
		}
		s := staticName{dev: d, network: network}
		if n, ok := idx.Networks[network]; ok {
			if dom := NetworkDomain(n); dom != "" && zones.owner[dom] == network {
				s.domain = dom
			}
		}
		s.label, s.derived = DeviceDNSLabel(d)
		out = append(out, s)
	}
	return out
}

// record is a name of a zone while the plan is built.
type dnsRecord struct {
	addresses []string
	static    string // the network of a static entry, "" for gw and a device
	device    string // the device, "" for a static entry and gw
	gateway   bool
}

// DNSNames builds the DNS plan of a configuration (plan §2.6, issue #166). id is the identity resolved
// for it, observed the network each device is observed in (device UUID → network UUID; a configured
// device without `network` is named in the domain of that network). The result is deterministic and
// sorted, so the document the proxy gets changes only when its content does.
//
// The records of a zone, in this precedence: the static entries under the domain (of any network), then
// gw.<domain> (the gateway's address in the network), then the devices: first those whose network the
// configuration decides (Validate keeps their names unique), then the devices placed by observation, by
// UUID. A device whose name is had already is taken (or shadowed by a static entry).
//
// A device's address is its `fixed_ip` when that lies in the network and no other device owns it now,
// else its most current address inside the network (Identity.Current); a WireGuard client's is its
// tunnel address.
func DNSNames(cfg *model.Configuration, id Identity, observed map[string]string) DNSPlan {
	idx, _ := BuildIndex(cfg)
	zones := newZoneIndex(idx)
	plan := DNSPlan{Devices: map[string]DeviceDNS{}}

	records := map[string]map[string]*dnsRecord{} // domain → name → record
	for _, d := range zones.domains {
		records[d] = map[string]*dnsRecord{}
	}

	// 1. the static entries under a domain, of any network
	for _, nid := range sortedKeys(idx.Networks) {
		for _, e := range networkStaticEntries(idx.Networks[nid]) {
			name := normalDNSName(e.Name)
			dom := zones.of(name)
			if dom == "" || strings.HasPrefix(name, "*.") {
				continue
			}
			if r, ok := records[dom][name]; ok {
				// a zone name is a static entry of one network (Validate); else the network that owns the
				// domain wins, then the lowest UUID (the first one here)
				if r.static == zones.owner[dom] || nid != zones.owner[dom] {
					continue
				}
			}
			records[dom][name] = &dnsRecord{addresses: append([]string(nil), e.Addresses...), static: nid}
		}
	}

	// 2. the gateway's own name
	for _, dom := range zones.domains {
		n := zones.nets[zones.owner[dom]]
		gw, ok := gatewayAddr(n)
		name := dnsGatewayLabel + "." + dom
		if _, taken := records[dom][name]; ok && !taken {
			records[dom][name] = &dnsRecord{addresses: []string{gw.String()}, gateway: true}
		}
	}

	// 3. the devices: those the configuration places first, then those placed by observation
	type candidate struct {
		dev     *DeviceInfo
		network string
	}
	var placed, seen []candidate
	for _, s := range staticNames(idx, zones) {
		placed = append(placed, candidate{s.dev, s.network})
	}
	for _, did := range sortedKeys(idx.Devices) {
		d := idx.Devices[did]
		if d.Origin == OriginConfigured && d.Network == "" {
			seen = append(seen, candidate{d, observed[did]})
		}
	}
	for _, c := range append(placed, seen...) {
		dns := deviceDNS(c.dev, c.network, idx, zones, id)
		if dns.FQDN != "" {
			dom := strings.TrimPrefix(dns.FQDN, dns.Label+".")
			if r, ok := records[dom][dns.FQDN]; ok {
				switch {
				case r.static != "":
					dns.Status = DNSShadowed
				default:
					dns.Status, dns.TakenBy = DNSTaken, r.device
				}
			} else {
				r := &dnsRecord{device: c.dev.ID}
				if dns.Status == DNSResolves {
					r.addresses = []string{dns.Address.String()}
				}
				records[dom][dns.FQDN] = r
			}
		}
		plan.Devices[c.dev.ID] = dns
	}

	// the zones and the reverse names: one name per address, gw wins, then the smaller name
	type ptrName struct {
		name    string
		gateway bool
	}
	reverse := map[netip.Addr]ptrName{}
	ptr := func(a netip.Addr, p ptrName) {
		if old, ok := reverse[a]; ok && (old.gateway && !p.gateway || old.gateway == p.gateway && old.name <= p.name) {
			return
		}
		reverse[a] = p
	}
	for _, dom := range zones.domains {
		z := DNSZone{Domain: dom, Network: zones.owner[dom]}
		z.Gateway, _ = gatewayAddr(zones.nets[z.Network])
		for _, name := range sortedKeys(records[dom]) {
			r := records[dom][name]
			if len(r.addresses) == 0 {
				continue // a device without an address claims its name, but has no record
			}
			z.Records = append(z.Records, model.DnsStaticEntry{Name: name, Addresses: r.addresses})
			if r.gateway || r.device != "" {
				if a, ok := parseAddr(r.addresses[0]); ok {
					ptr(a, ptrName{name, r.gateway})
				}
			}
		}
		plan.Zones = append(plan.Zones, z)
	}
	for _, a := range sortedAddrs(reverse) {
		plan.Reverse = append(plan.Reverse, DNSReverse{Address: a, Name: reverse[a].name})
	}
	return plan
}

func sortedAddrs[V any](m map[netip.Addr]V) []netip.Addr {
	out := make([]netip.Addr, 0, len(m))
	for a := range m {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Less(out[j]) })
	return out
}

// gatewayAddr returns the gateway's address in a network.
func gatewayAddr(n *NetInfo) (netip.Addr, bool) {
	var s string
	switch {
	case n == nil:
		return netip.Addr{}, false
	case n.Lan != nil:
		s = n.Lan.Address
	case n.WG != nil:
		s = n.WG.Address
	}
	p, ok := parsePrefix(s)
	return p.Addr(), ok
}

// deviceDNS works out a device's label, domain and address; the status is resolves, or why the device
// has no name. Whether another name takes it is decided by the caller.
func deviceDNS(d *DeviceInfo, network string, idx *Index, zones zoneIndex, id Identity) DeviceDNS {
	out := DeviceDNS{Network: network}
	out.Label, out.Derived = DeviceDNSLabel(d)
	if out.Label == "" {
		out.Status = DNSNoLabel
		return out
	}
	n, ok := idx.Networks[network]
	dom := ""
	if ok {
		dom = NetworkDomain(n)
	}
	if dom == "" || zones.owner[dom] != network {
		out.Status = DNSNoDomain
		return out
	}
	out.FQDN = out.Label + "." + dom
	rng := NetworkRange(n)
	switch {
	case d.Client != nil:
		if a, ok := parseAddr(d.Client.Address); ok {
			out.Address = a
		}
	case d.Device != nil:
		if d.Device.FixedIp != nil {
			// the reservation, unless another device holds the address by a stronger claim now
			if a, ok := parseAddr(*d.Device.FixedIp); ok && inRange(rng, a) {
				if owner, owned := id.Owner[a]; !owned || owner == d.ID {
					out.Address = a
				}
			}
		}
		if !out.Address.IsValid() {
			for _, a := range id.Current[d.ID] {
				if inRange(rng, a) {
					out.Address = a
					break
				}
			}
		}
	}
	switch {
	case out.Address.IsValid():
		out.Status = DNSResolves
	case d.Device != nil && len(id.Current[d.ID]) > 0:
		out.Status = DNSOutsideNetwork
	default:
		out.Status = DNSNoAddress
	}
	return out
}

// DNSNameWarnings reports the configured devices without a `network` that lose their DNS name in the
// domain they are placed in now (DNSPlacement): another device or the gateway's gw has it (dns_name_taken,
// at the device's name), or a static entry has it and wins (static_entry_shadows_device, at the static
// entry, as Warnings reports it for a device whose network is configured). Validate cannot refuse them,
// because where such a device is named depends on where it is seen. id and observed are as for DNSNames.
func DNSNameWarnings(cfg *model.Configuration, id Identity, observed map[string]string) []Warning {
	idx, _ := BuildIndex(cfg)
	plan := DNSNames(cfg, id, observed)
	var out []Warning
	for _, did := range sortedKeys(idx.Devices) {
		d := idx.Devices[did]
		dns, ok := plan.Devices[did]
		if !ok || d.Origin != OriginConfigured || d.Network != "" {
			continue
		}
		switch dns.Status {
		case DNSTaken:
			var msg string
			if dns.TakenBy == "" {
				msg = fmt.Sprintf("device %s is named %s in the network it is observed in, the gateway's own name; set another dns_name",
					quote(d.Name), dns.FQDN)
			} else {
				msg = fmt.Sprintf("device %s is named %s in the network it is observed in, but that is the name of device %s; "+
					"set a dns_name, or set the device's network so that the validation checks its name", quote(d.Name), dns.FQDN,
					quote(idx.NameOf(KindDevice, dns.TakenBy)))
			}
			out = append(out, Warning{Path: dnsNamePath(d, dns.Derived), Code: CodeDNSNameTaken, Message: msg})
		case DNSShadowed:
			for _, nid := range sortedKeys(idx.Networks) {
				n := idx.Networks[nid]
				for i, e := range networkStaticEntries(n) {
					if normalDNSName(e.Name) != dns.FQDN {
						continue
					}
					out = append(out, Warning{
						Path: schema.Pointer(n.Path+"/dns/static_entries", itoa(i)) + "/name",
						Code: CodeStaticEntryShadowsDevice,
						Message: fmt.Sprintf("the static entry %s is the DNS name of device %s in the network it is observed in: the "+
							"static entry wins and the device's name is not answered", dns.FQDN, quote(d.Name)),
					})
				}
			}
		}
	}
	sortWarnings(out)
	return out
}

// ---- validation ---------------------------------------------------------------------------

// networkDNS checks the DNS block of a network, LAN or WireGuard: its static entries and its domain.
// What depends on other networks (the same domain twice, nested domains, a zone name in two networks)
// is checked by dnsZones.
func (v *validator) networkDNS(path string, static *[]model.DnsStaticEntry, domain *string) {
	seen := map[string]bool{}
	for i, e := range deref(static) {
		p := schema.Pointer(path+"/static_entries", itoa(i))
		name := normalDNSName(e.Name)
		if seen[name] {
			v.add(p+"/name", CodeDuplicateName, "%q has two static entries", e.Name)
		}
		seen[name] = true
		for j, a := range e.Addresses {
			if _, ok := parseAddr(a); !ok {
				v.add(schema.Pointer(p+"/addresses", itoa(j)), CodeInvalidAddress, "must be an IPv4 address")
			}
		}
	}
	if domain != nil {
		if reason, reserved := ReservedDomain(*domain); reserved {
			v.add(path+"/domain", CodeReservedDomain, "%s cannot be a network's domain: %s", *domain, reason)
		}
	}
}

// dnsZones checks the domains of all networks against each other, and the static entries that lie in a
// zone: a domain is one network's (duplicate_domain), no domain lies under another's (nested_domain), a
// zone name is a static entry of one network only (duplicate_name), and gw.<domain> is the gateway's
// (reserved_name).
func (v *validator) dnsZones() {
	type owned struct{ network, domain string }
	var domains []owned
	first := map[string]string{} // domain → the network with the lowest UUID that has it
	for _, id := range sortedKeys(v.idx.Networks) {
		n := v.idx.Networks[id]
		d := NetworkDomain(n)
		if d == "" {
			continue
		}
		if other, dup := first[d]; dup {
			v.add(n.Path+"/dns/domain", CodeDuplicateDomain, "%s is already the domain of network %s; a domain belongs to one network",
				d, quote(v.idx.NameOf(KindNetwork, other)))
			continue
		}
		first[d] = id
		domains = append(domains, owned{id, d})
	}
	for _, a := range domains {
		for _, b := range domains {
			if a.domain != b.domain && InDomain(a.domain, b.domain) {
				v.add(v.idx.Networks[a.network].Path+"/dns/domain", CodeNestedDomain,
					"%s lies under %s, the domain of network %s: two zones would answer the same names", a.domain, b.domain,
					quote(v.idx.NameOf(KindNetwork, b.network)))
			}
		}
	}

	zones := newZoneIndex(v.idx)
	entries := map[string]string{} // zone name → the network whose static entry it is
	for _, id := range sortedKeys(v.idx.Networks) {
		n := v.idx.Networks[id]
		for i, e := range networkStaticEntries(n) {
			name := normalDNSName(e.Name)
			dom := zones.of(name)
			if dom == "" || strings.HasPrefix(name, "*.") {
				continue
			}
			path := schema.Pointer(n.Path+"/dns/static_entries", itoa(i)) + "/name"
			if name == dnsGatewayLabel+"."+dom {
				v.add(path, CodeReservedName, "%s is the gateway's own name in network %s; a static entry cannot take it", name,
					quote(v.idx.NameOf(KindNetwork, zones.owner[dom])))
				continue
			}
			if other, dup := entries[name]; dup && other != id {
				v.add(path, CodeDuplicateName, "%s is a static entry of network %s too; a name of a zone has one entry", name,
					quote(v.idx.NameOf(KindNetwork, other)))
				continue
			}
			entries[name] = id
		}
	}
}

// dnsNames checks the DNS names of the devices whose domain the configuration decides (configured
// devices with a network, WireGuard clients): two of them with one name in a domain are refused
// (duplicate_dns_name, at every one after the first by UUID), and so is gw, the gateway's own name.
// Devices placed by observation are named at runtime (DNSNames) and warned about in the preview.
func (v *validator) dnsNames() {
	zones := newZoneIndex(v.idx)
	taken := map[string]staticName{} // fqdn → the first device with it
	for _, s := range staticNames(v.idx, zones) {
		fqdn := s.fqdn()
		if fqdn == "" {
			continue
		}
		if s.label == dnsGatewayLabel {
			v.add(s.path(), CodeReservedName, "%s is the gateway's own name; %s", fqdn, dnsNameAdvice(s.dev, nil))
			continue
		}
		if other, dup := taken[fqdn]; dup {
			v.add(s.path(), CodeDuplicateDNSName, "%s is already the DNS name of %s; %s", fqdn, dnsWhat(other.dev),
				dnsNameAdvice(s.dev, other.dev))
			continue
		}
		taken[fqdn] = s
	}
}

// dnsNameAdvice is the way out a message about the DNS name of d offers, other being the device that has the name
// already (nil for the gateway's own name). A configured device takes a dns_name; a WireGuard client has none, its
// name is always derived from its name, so it is renamed, or the configured device it collides with takes a dns_name.
func dnsNameAdvice(d, other *DeviceInfo) string {
	switch {
	case d.Origin != OriginClient && other == nil:
		return "set another dns_name"
	case d.Origin != OriginClient:
		return "set a dns_name"
	case other != nil && other.Origin != OriginClient:
		return "rename the WireGuard client, or set a dns_name on " + dnsWhat(other)
	}
	return "rename the WireGuard client (its DNS name is derived from its name)"
}

// dnsWhat names a member of the device namespace in a message.
func dnsWhat(d *DeviceInfo) string {
	if d.Origin == OriginClient {
		return "WireGuard client " + quote(d.Name)
	}
	return "device " + quote(d.Name)
}

// ---- warnings -----------------------------------------------------------------------------

// dnsWarnings are the warnings about the domains and the DNS names of a configuration (see the Code
// constants in warnings.go). The references may be names or UUIDs.
func dnsWarnings(idx *Index) []Warning {
	var out []Warning
	zones := newZoneIndex(idx)
	for _, id := range sortedKeys(idx.Networks) {
		n := idx.Networks[id]
		dom := NetworkDomain(n)
		if dom == "" {
			continue
		}
		if _, reserved := ReservedDomain(dom); !reserved {
			switch {
			case TopLevelDomain(dom):
				out = append(out, Warning{Path: n.Path + "/dns/domain", Code: CodeDomainIsTopLevel, Message: fmt.Sprintf(
					"the gateway answers every name under .%s itself; real names under it become NXDOMAIN for every client "+
						"(use a domain under .internal, .test or home.arpa)", dom)})
			case !PrivateDomain(dom):
				out = append(out, Warning{Path: n.Path + "/dns/domain", Code: CodeDomainNotPrivate, Message: fmt.Sprintf(
					"%s is not under .internal, .test or home.arpa: the gateway answers every name under it itself, so names "+
						"under it no longer go upstream", dom)})
			}
		}
		if n.Lan != nil {
			out = append(out, dhcpDomainWarnings(n, dom)...)
		}
	}

	names := staticNames(idx, zones)
	byFQDN := map[string]staticName{}
	for _, s := range names {
		if f := s.fqdn(); f != "" {
			if _, dup := byFQDN[f]; !dup {
				byFQDN[f] = s
			}
		}
	}
	for _, id := range sortedKeys(idx.Networks) {
		n := idx.Networks[id]
		for i, e := range networkStaticEntries(n) {
			if s, ok := byFQDN[normalDNSName(e.Name)]; ok {
				out = append(out, Warning{
					Path: schema.Pointer(n.Path+"/dns/static_entries", itoa(i)) + "/name",
					Code: CodeStaticEntryShadowsDevice,
					Message: fmt.Sprintf("the static entry %s is the DNS name of %s: the static entry wins and the device's name "+
						"is not answered", normalDNSName(e.Name), dnsWhat(s.dev)),
				})
			}
		}
	}

	// a name that gives no label: only where a domain could name the device
	for _, did := range sortedKeys(idx.Devices) {
		d := idx.Devices[did]
		if d.Origin != OriginConfigured || len(zones.domains) == 0 {
			continue
		}
		if label, derived := DeviceDNSLabel(d); label != "" || !derived {
			continue
		}
		if d.Network != "" {
			nid, ok := idx.Resolve(KindNetwork, d.Network)
			if !ok || NetworkDomain(idx.Networks[nid]) == "" {
				continue
			}
		}
		out = append(out, Warning{Path: d.Path + "/name", Code: CodeDNSNameUnderivable,
			Message: fmt.Sprintf("%s gives no DNS name; set a dns_name", quote(d.Name))})
	}
	return out
}

// dhcpDomainWarnings are the warnings about a local network's DHCP options that work against its domain.
func dhcpDomainWarnings(n *NetInfo, dom string) []Warning {
	var out []Warning
	d := n.Lan.Dhcp
	if d == nil || (d.Enabled != nil && !*d.Enabled) || d.Options == nil {
		return nil
	}
	o := d.Options
	if o.Domain != nil && *o.Domain != "" && normalDNSName(*o.Domain) != dom {
		out = append(out, Warning{Path: n.Path + "/dhcp/options/domain", Code: CodeDHCPDomainDiffers, Message: fmt.Sprintf(
			"DHCP hands out the search domain %s, but the network's DNS domain is %s: the devices' short names are looked up "+
				"under %s, where the gateway has no names", *o.Domain, dom, *o.Domain)})
	}
	redirect := n.Lan.Dns != nil && n.Lan.Dns.RedirectHardcoded != nil && *n.Lan.Dns.RedirectHardcoded
	if servers := deref(o.DnsServers); len(servers) > 0 && !redirect {
		gw, _ := gatewayAddr(n)
		bypassed := true
		for _, s := range servers {
			if a, ok := parseAddr(s); ok && a == gw {
				bypassed = false
			}
		}
		if bypassed {
			out = append(out, Warning{Path: n.Path + "/dhcp/options/dns_servers", Code: CodeDNSDomainBypassed, Message: fmt.Sprintf(
				"DHCP hands out DNS servers without the gateway (%s) and dns.redirect_hardcoded is off: the devices never ask "+
					"the gateway, so the names under %s do not resolve for them", gw, dom)})
		}
	}
	return out
}

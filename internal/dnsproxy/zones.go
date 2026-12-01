package dnsproxy

import (
	"net"
	"net/netip"
	"sort"
	"strings"

	"github.com/miekg/dns"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// This file is the gateway's own names (issue #166, plan §2.6): the zone of every network with a domain and the
// reverse names of the devices in them. The proxy is authoritative for a zone and answers it for every client, the
// same way whichever network the client is in:
//
//	a name with a record   A and ANY get its addresses (TTL 60 s); every other type is NODATA
//	the apex               SOA, NS (gw.<domain>) and the A records of a static entry equal to the domain; else NODATA
//	an empty non-terminal  NODATA (an ancestor of a record, b.lab.internal of a.b.lab.internal)
//	any other name         NXDOMAIN; it never goes upstream, so internal names do not leak
//
// Negative answers carry the zone's SOA (RFC 2308), whose minimum keeps them in a client's cache for 30 s. Answers
// are never cached here: a new generation (an address that changed) is answered at once. A reverse name of a known
// address gets its PTR; an unknown one goes upstream as before.

// maxName is the longest name the DNS has (RFC 1035), without the root's dot.
const maxName = 253

// zoneIndex is the zones and the reverse names of one configuration, worked out once.
type zoneIndex struct {
	zones []*parsedZone
	// reverse maps a reverse name (lower case, `d.c.b.a.in-addr.arpa.`) to the name of the address (with the dot)
	reverse map[string]string
	// serial is the SOA serial of every zone: the generation. Nothing compares it (no secondaries, no transfers).
	serial uint32
}

type parsedZone struct {
	domain string // lower case, without the dot
	// names maps a record's name (lower case, without the dot) to its addresses
	names map[string][]net.IP
	// between are the empty non-terminals: proper ancestors of a record inside the zone
	between map[string]bool
}

// parseZones builds the index of a configuration's zones and reverse names. A record whose name cannot be a DNS name
// (longer than 253 characters, a label longer than 63) is left out and returned, so an answer can always be packed.
func parseZones(c *model.DnsServiceConfig) (zoneIndex, []string) {
	idx := zoneIndex{reverse: map[string]string{}, serial: uint32(c.Generation)}
	var dropped []string
	if c.Zones != nil {
		for _, z := range *c.Zones {
			pz := &parsedZone{domain: plainName(z.Domain), names: map[string][]net.IP{}, between: map[string]bool{}}
			for _, r := range z.Records {
				name := plainName(r.Name)
				if !validName(name) || !inZone(name, pz.domain) {
					dropped = append(dropped, r.Name)
					continue
				}
				ips := pz.names[name]
				for _, a := range r.Addresses {
					if ip, err := netip.ParseAddr(a); err == nil && ip.Is4() {
						ips = append(ips, net.IP(ip.AsSlice()))
					}
				}
				pz.names[name] = ips
				for n := name; n != pz.domain; {
					_, parent, _ := strings.Cut(n, ".")
					if parent == pz.domain || parent == "" {
						break
					}
					pz.between[parent] = true
					n = parent
				}
			}
			idx.zones = append(idx.zones, pz)
		}
	}
	// the longest domain first: zones never nest (the validation refuses it), but a document that skipped it still
	// answers a name from the most specific zone
	sort.SliceStable(idx.zones, func(i, j int) bool { return len(idx.zones[i].domain) > len(idx.zones[j].domain) })
	if c.Reverse != nil {
		for _, r := range *c.Reverse {
			a, err := netip.ParseAddr(r.Address)
			name := plainName(r.Name)
			if err != nil || !a.Is4() || !validName(name) {
				dropped = append(dropped, r.Name)
				continue
			}
			rev, err := dns.ReverseAddr(a.String())
			if err != nil {
				continue
			}
			if _, dup := idx.reverse[rev]; !dup {
				idx.reverse[rev] = name + "."
			}
		}
	}
	return idx, dropped
}

// plainName is a name in lower case without the root's dot.
func plainName(n string) string { return strings.TrimSuffix(strings.ToLower(n), ".") }

func validName(n string) bool {
	if n == "" || len(n) > maxName {
		return false
	}
	_, ok := dns.IsDomainName(n + ".")
	return ok
}

// inZone reports whether a plain name is the domain or lies under it.
func inZone(name, domain string) bool { return name == domain || strings.HasSuffix(name, "."+domain) }

// zoneOf returns the zone a plain name lies in, nil when it lies in none.
func (z *zoneIndex) zoneOf(name string) *parsedZone {
	for _, pz := range z.zones {
		if inZone(name, pz.domain) {
			return pz
		}
	}
	return nil
}

// soa is the zone's SOA record at its apex (lower case): the gateway is the primary, and the minimum is the TTL of a
// negative answer.
func (pz *parsedZone) soa(serial uint32) *dns.SOA {
	apex := pz.domain + "."
	return &dns.SOA{Hdr: dns.RR_Header{Name: apex, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: negativeTTL},
		Ns: "gw." + apex, Mbox: "hostmaster." + apex, Serial: serial, Refresh: 3600, Retry: 600, Expire: 86400, Minttl: negativeTTL}
}

// answerZone answers a name of a zone; ok is false for a name outside every zone. name is the question's name in lower
// case with the dot; the records of the answer carry the name as asked (q.Name), so a client that randomises the case
// of its queries finds its own question in the answer.
func (z *zoneIndex) answerZone(r *dns.Msg, q dns.Question, name string) (*dns.Msg, bool) {
	plain := strings.TrimSuffix(name, ".")
	pz := z.zoneOf(plain)
	if pz == nil {
		return nil, false
	}
	m := new(dns.Msg)
	m.SetReply(r)
	m.Authoritative = true
	m.RecursionAvailable = true
	addrs, known := pz.names[plain]
	aRecords := func() {
		for _, ip := range addrs {
			m.Answer = append(m.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: staticTTL}, A: ip})
		}
	}
	switch {
	case plain == pz.domain:
		soa := pz.soa(z.serial)
		ns := &dns.NS{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: staticTTL}, Ns: "gw." + pz.domain + "."}
		switch q.Qtype {
		case dns.TypeSOA:
			soa.Hdr.Name = q.Name
			m.Answer = append(m.Answer, soa)
		case dns.TypeNS:
			m.Answer = append(m.Answer, ns)
		case dns.TypeA:
			aRecords()
		case dns.TypeANY:
			soa.Hdr.Name = q.Name
			m.Answer = append(m.Answer, soa, ns)
			aRecords()
		}
	case known:
		if q.Qtype == dns.TypeA || q.Qtype == dns.TypeANY {
			aRecords()
		}
	case pz.between[plain]:
		// an empty non-terminal: the name exists, without records of its own
	default:
		m.Rcode = dns.RcodeNameError
	}
	if len(m.Answer) == 0 {
		m.Ns = append(m.Ns, pz.soa(z.serial)) // NXDOMAIN or NODATA (RFC 2308)
	}
	return m, true
}

// answerReverse answers the reverse name of an address the configuration names; ok is false for any other name, which
// goes upstream as before.
func (z *zoneIndex) answerReverse(r *dns.Msg, q dns.Question, name string) (*dns.Msg, bool) {
	target, ok := z.reverse[name]
	if !ok {
		return nil, false
	}
	m := new(dns.Msg)
	m.SetReply(r)
	m.Authoritative = true
	m.RecursionAvailable = true
	if q.Qtype == dns.TypePTR || q.Qtype == dns.TypeANY {
		m.Answer = append(m.Answer, &dns.PTR{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: staticTTL}, Ptr: target})
	}
	return m, true
}

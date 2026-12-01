package dnsproxy

import (
	"context"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// The gateway's own names (issue #166, plan §2.6): the zones of the networks' domains and the reverse names of their
// devices. The loopback client of the tests' own sockets lies outside every network's range.

// zoneConfig has two networks with a domain each, as the API's document describes them: lab.internal of the network
// 10.10.0.0/24 (the gateway, a device, a static entry under the domain that is a record of the zone and a static entry
// of the network, the apex and a name two labels down) and other.internal of 10.20.0.0/24.
func zoneConfig() *model.DnsServiceConfig {
	rec := func(name string, addrs ...string) model.DnsStaticEntry {
		return model.DnsStaticEntry{Name: name, Addresses: addrs}
	}
	return &model.DnsServiceConfig{Generation: 7, Upstream: []string{"192.0.2.53"},
		Networks: []model.DnsServiceNetwork{
			{Gateway: "10.10.0.1", Clients: ptr("10.10.0.0/24"), StaticEntries: &[]model.DnsStaticEntry{
				rec("printer.lab", "10.10.0.77"), rec("mock-broker.lab.internal", "10.10.0.5")}},
			{Gateway: "10.20.0.1", Clients: ptr("10.20.0.0/24")},
		},
		Zones: &[]model.DnsServiceZone{
			{Domain: "lab.internal", Records: []model.DnsStaticEntry{
				rec("a.b.lab.internal", "10.10.0.60"),
				rec("gw.lab.internal", "10.10.0.1"),
				rec("kamera-flur-1.lab.internal", "10.10.0.11"),
				rec("lab.internal", "10.10.0.2"),
				rec("mock-broker.lab.internal", "10.10.0.5"),
			}},
			{Domain: "other.internal", Records: []model.DnsStaticEntry{
				rec("cam.other.internal", "10.20.0.30"),
				rec("gw.other.internal", "10.20.0.1"),
			}},
		},
		Reverse: &[]model.DnsReverseEntry{
			{Address: "10.10.0.1", Name: "gw.lab.internal"},
			{Address: "10.10.0.11", Name: "kamera-flur-1.lab.internal"},
			{Address: "10.20.0.1", Name: "gw.other.internal"},
			{Address: "10.20.0.30", Name: "cam.other.internal"},
		},
	}
}

// askFrom asks the proxy as the given client (the answer and its log entry), without a socket.
func askFrom(t *testing.T, s *Server, client, name string, qtype uint16) (*dns.Msg, model.DnsQueryLogEntry) {
	t.Helper()
	q := new(dns.Msg)
	q.SetQuestion(dns.Fqdn(name), qtype)
	r, e := s.answer(context.Background(), q, mustAddr(client))
	return r, e
}

func addrsOf(r *dns.Msg) []string {
	var out []string
	for _, rr := range r.Answer {
		if a, ok := rr.(*dns.A); ok {
			out = append(out, a.A.String())
		}
	}
	return out
}

// soaOf returns the SOA of the authority section, nil without one.
func soaOf(r *dns.Msg) *dns.SOA {
	for _, rr := range r.Ns {
		if s, ok := rr.(*dns.SOA); ok {
			return s
		}
	}
	return nil
}

// wantNegative checks a negative answer of the zone lab.internal: the rcode, no answer, the zone's SOA in the authority
// section with the negative TTL, and the authority flag.
func wantNegative(t *testing.T, what string, r *dns.Msg, rcode int) {
	t.Helper()
	if r.Rcode != rcode || len(r.Answer) != 0 || !r.Authoritative {
		t.Errorf("%s: rcode %s, %d answers, aa=%v, want %s without an answer from the zone", what, dns.RcodeToString[r.Rcode],
			len(r.Answer), r.Authoritative, dns.RcodeToString[rcode])
	}
	soa := soaOf(r)
	if soa == nil || soa.Hdr.Name != "lab.internal." || soa.Ns != "gw.lab.internal." || soa.Mbox != "hostmaster.lab.internal." ||
		soa.Minttl != negativeTTL || soa.Hdr.Ttl != negativeTTL || soa.Serial != 7 {
		t.Errorf("%s: SOA %v, want the zone's with a minimum of %d s", what, soa, negativeTTL)
	}
}

func TestADeviceNameIsAnsweredFromItsZoneWithAShortTTL(t *testing.T) {
	up := &fakeUpstream{}
	_, addr := running(t, up, zoneConfig(), nil)
	for _, network := range []string{"udp", "tcp"} {
		r := ask(t, addr, network, "kamera-flur-1.lab.internal", dns.TypeA)
		if r.Rcode != dns.RcodeSuccess || !r.Authoritative || !r.RecursionAvailable || len(r.Answer) != 1 {
			t.Fatalf("%s: %v", network, r)
		}
		a := r.Answer[0].(*dns.A)
		if a.A.String() != "10.10.0.11" || a.Hdr.Ttl != staticTTL {
			t.Errorf("%s: %v, want 10.10.0.11 with a TTL of %d s", network, a, staticTTL)
		}
	}
	if up.count() != 0 {
		t.Errorf("a name of a zone went upstream: %v", up.calls)
	}
}

func TestAnUnknownNameInAZoneIsNXDOMAINAndNeverForwarded(t *testing.T) {
	up := &fakeUpstream{}
	s, addr := running(t, up, zoneConfig(), nil)
	for _, qtype := range []uint16{dns.TypeA, dns.TypeAAAA, dns.TypeMX} {
		wantNegative(t, "unknown.lab.internal "+dns.TypeToString[qtype], ask(t, addr, "udp", "unknown.lab.internal", qtype), dns.RcodeNameError)
	}
	// a name below a device's name does not exist either
	wantNegative(t, "x.kamera-flur-1.lab.internal", ask(t, addr, "udp", "x.kamera-flur-1.lab.internal", dns.TypeA), dns.RcodeNameError)
	// nor from a client of a network
	r, e := askFrom(t, s, "10.10.0.31", "unknown.lab.internal", dns.TypeA)
	wantNegative(t, "from the network", r, dns.RcodeNameError)
	if e.Rcode != "NXDOMAIN" || e.Cached != nil {
		t.Errorf("log entry %+v", e)
	}
	if up.count() != 0 {
		t.Errorf("an unknown name of a zone went upstream: %v", up.calls)
	}
}

func TestAAAAAndOtherTypesOfAKnownNameAreNODATA(t *testing.T) {
	up := &fakeUpstream{}
	s, addr := running(t, up, zoneConfig(), nil)
	for _, qtype := range []uint16{dns.TypeAAAA, dns.TypeHTTPS, dns.TypeSVCB, dns.TypeMX, dns.TypeTXT} {
		wantNegative(t, "kamera-flur-1.lab.internal "+dns.TypeToString[qtype], ask(t, addr, "udp", "kamera-flur-1.lab.internal", qtype), dns.RcodeSuccess)
	}
	// the log says that the AAAA records are stripped, as for a static entry
	_, e := askFrom(t, s, "10.10.0.31", "kamera-flur-1.lab.internal", dns.TypeAAAA)
	if e.Rcode != "NOERROR" || e.StrippedAaaa == nil || !*e.StrippedAaaa || e.Answers != nil {
		t.Errorf("log entry %+v", e)
	}
	if up.count() != 0 {
		t.Errorf("the upstream was asked: %v", up.calls)
	}
}

func TestTheApexAnswersSOAAndNSAndTheAOfAStaticEntry(t *testing.T) {
	up := &fakeUpstream{}
	_, addr := running(t, up, zoneConfig(), nil)
	r := ask(t, addr, "udp", "lab.internal", dns.TypeSOA)
	if soa, ok := firstRR[*dns.SOA](r); r.Rcode != dns.RcodeSuccess || !r.Authoritative || !ok || soa.Ns != "gw.lab.internal." || soa.Serial != 7 {
		t.Errorf("SOA: %v", r)
	}
	r = ask(t, addr, "udp", "lab.internal", dns.TypeNS)
	if ns, ok := firstRR[*dns.NS](r); r.Rcode != dns.RcodeSuccess || !ok || ns.Ns != "gw.lab.internal." {
		t.Errorf("NS: %v", r)
	}
	// the static entry equal to the domain gives the apex its address
	if r := ask(t, addr, "udp", "lab.internal", dns.TypeA); r.Rcode != dns.RcodeSuccess || strings.Join(addrsOf(r), ",") != "10.10.0.2" {
		t.Errorf("A: %v", r)
	}
	r = ask(t, addr, "tcp", "lab.internal", dns.TypeANY)
	_, hasSOA := firstRR[*dns.SOA](r)
	_, hasNS := firstRR[*dns.NS](r)
	if !hasSOA || !hasNS || strings.Join(addrsOf(r), ",") != "10.10.0.2" {
		t.Errorf("ANY: %v", r)
	}
	wantNegative(t, "TXT", ask(t, addr, "udp", "lab.internal", dns.TypeTXT), dns.RcodeSuccess)
	// an apex without such an entry has no A record
	if r := ask(t, addr, "udp", "other.internal", dns.TypeA); r.Rcode != dns.RcodeSuccess || len(r.Answer) != 0 || soaOf(r) == nil {
		t.Errorf("an apex without an address: %v", r)
	}
	if up.count() != 0 {
		t.Errorf("the upstream was asked: %v", up.calls)
	}
}

// firstRR returns the first record of the answer of the type.
func firstRR[T dns.RR](r *dns.Msg) (T, bool) {
	for _, rr := range r.Answer {
		if v, ok := rr.(T); ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

func TestAnEmptyNonTerminalIsNODATA(t *testing.T) {
	up := &fakeUpstream{}
	_, addr := running(t, up, zoneConfig(), nil)
	// b.lab.internal exists, because a.b.lab.internal does
	wantNegative(t, "b.lab.internal", ask(t, addr, "udp", "b.lab.internal", dns.TypeA), dns.RcodeSuccess)
	if r := ask(t, addr, "udp", "a.b.lab.internal", dns.TypeA); strings.Join(addrsOf(r), ",") != "10.10.0.60" {
		t.Errorf("a.b.lab.internal: %v", r)
	}
	wantNegative(t, "c.b.lab.internal", ask(t, addr, "udp", "c.b.lab.internal", dns.TypeA), dns.RcodeNameError)
	if up.count() != 0 {
		t.Errorf("the upstream was asked: %v", up.calls)
	}
}

func TestThePTROfADeviceAddressIsItsName(t *testing.T) {
	up := &fakeUpstream{}
	s, addr := running(t, up, zoneConfig(), nil)
	for name, want := range map[string]string{
		"11.0.10.10.in-addr.arpa": "kamera-flur-1.lab.internal.",
		"1.0.10.10.IN-ADDR.ARPA":  "gw.lab.internal.",
		"30.0.20.10.in-addr.arpa": "cam.other.internal.",
	} {
		r := ask(t, addr, "udp", name, dns.TypePTR)
		p, ok := firstRR[*dns.PTR](r)
		if r.Rcode != dns.RcodeSuccess || !r.Authoritative || !ok || p.Ptr != want || p.Hdr.Ttl != staticTTL || p.Hdr.Name != dns.Fqdn(name) {
			t.Errorf("%s: %v, want %s", name, r, want)
		}
	}
	// ANY gets the PTR too; another type of the name is NODATA
	if r := ask(t, addr, "tcp", "11.0.10.10.in-addr.arpa", dns.TypeANY); len(r.Answer) != 1 {
		t.Errorf("ANY: %v", r)
	}
	if r := ask(t, addr, "udp", "11.0.10.10.in-addr.arpa", dns.TypeA); r.Rcode != dns.RcodeSuccess || len(r.Answer) != 0 {
		t.Errorf("A of a reverse name: %v", r)
	}
	// the log names the target without the root's dot
	_, e := askFrom(t, s, "10.10.0.31", "11.0.10.10.in-addr.arpa", dns.TypePTR)
	if e.Answers == nil || strings.Join(*e.Answers, ",") != "kamera-flur-1.lab.internal" {
		t.Errorf("log entry %+v", e)
	}
	if up.count() != 0 {
		t.Errorf("the upstream was asked: %v", up.calls)
	}
}

func TestAnUnknownReverseNameStillGoesUpstream(t *testing.T) {
	up := &fakeUpstream{}
	_, addr := running(t, up, zoneConfig(), nil)
	ask(t, addr, "udp", "99.0.10.10.in-addr.arpa", dns.TypePTR)
	if up.count() != 1 || !strings.Contains(up.calls[0], "99.0.10.10.in-addr.arpa. PTR") {
		t.Errorf("the reverse name of an unknown address: %v", up.calls)
	}
}

// A static entry under a domain is a record of the zone (the API puts it there), and only the zone answers it: the
// same answer for a client inside the network that has the entry, a client of another network and one outside all,
// with the zone's SOA in a negative answer, which a static entry of a network never has.
func TestAStaticEntryInAZoneIsAnsweredTheSameForClientsOfEveryNetwork(t *testing.T) {
	up := &fakeUpstream{}
	s, _ := running(t, up, zoneConfig(), nil)
	for _, client := range []string{"10.10.0.31", "10.20.0.9", "192.168.1.1"} {
		r, _ := askFrom(t, s, client, "mock-broker.lab.internal", dns.TypeA)
		if r.Rcode != dns.RcodeSuccess || strings.Join(addrsOf(r), ",") != "10.10.0.5" {
			t.Errorf("A from %s: %v", client, r)
		}
		r, _ = askFrom(t, s, client, "mock-broker.lab.internal", dns.TypeAAAA)
		wantNegative(t, "AAAA from "+client, r, dns.RcodeSuccess)
	}
	// a static entry outside every zone keeps the scope of its network
	if r, _ := askFrom(t, s, "10.10.0.31", "printer.lab", dns.TypeA); strings.Join(addrsOf(r), ",") != "10.10.0.77" || soaOf(r) != nil {
		t.Errorf("printer.lab from its network: %v", r)
	}
	if up.count() != 0 {
		t.Errorf("the upstream was asked: %v", up.calls)
	}
	if r, _ := askFrom(t, s, "10.20.0.9", "printer.lab", dns.TypeA); len(r.Answer) != 0 || up.count() != 1 {
		t.Errorf("printer.lab from another network is not that network's: %v, %v", r, up.calls)
	}
}

func TestZonesAreAnsweredForClientsOfEveryNetwork(t *testing.T) {
	up := &fakeUpstream{}
	s, _ := running(t, up, zoneConfig(), nil)
	for _, c := range []struct{ client, name, want string }{
		{"10.20.0.9", "kamera-flur-1.lab.internal", "10.10.0.11"}, // a client of the other network
		{"10.10.0.31", "cam.other.internal", "10.20.0.30"},
		{"10.10.0.31", "kamera-flur-1.lab.internal", "10.10.0.11"},
		{"10.20.0.9", "gw.lab.internal", "10.10.0.1"},
		{"192.168.1.1", "gw.other.internal", "10.20.0.1"}, // outside every network
	} {
		if r, _ := askFrom(t, s, c.client, c.name, dns.TypeA); r.Rcode != dns.RcodeSuccess || strings.Join(addrsOf(r), ",") != c.want {
			t.Errorf("%s from %s: %v, want %s", c.name, c.client, r, c.want)
		}
	}
	if up.count() != 0 {
		t.Errorf("the upstream was asked: %v", up.calls)
	}
}

func TestNamesOutsideEveryZoneAreForwardedAsBefore(t *testing.T) {
	up := &fakeUpstream{answer: okAnswer(aRecord("example.test.", "203.0.113.10", 300))}
	_, addr := running(t, up, zoneConfig(), nil)
	// a name that ends like a domain without being under it, a parent of a domain and a name elsewhere
	for _, name := range []string{"xlab.internal", "internal", "example.test"} {
		ask(t, addr, "udp", name, dns.TypeA)
	}
	if up.count() != 3 {
		t.Errorf("%d upstream queries, want 3: %v", up.count(), up.calls)
	}
}

func TestANewGenerationChangesTheAnswerOfAName(t *testing.T) {
	up := &fakeUpstream{}
	s, addr := running(t, up, zoneConfig(), nil)
	if r := ask(t, addr, "udp", "kamera-flur-1.lab.internal", dns.TypeA); strings.Join(addrsOf(r), ",") != "10.10.0.11" {
		t.Fatalf("%v", r)
	}
	next := zoneConfig()
	next.Generation = 8
	(*next.Zones)[0].Records[2].Addresses = []string{"10.10.0.21"}
	s.SetConfig(next)
	if r := ask(t, addr, "udp", "kamera-flur-1.lab.internal", dns.TypeA); strings.Join(addrsOf(r), ",") != "10.10.0.21" {
		t.Errorf("after the new generation: %v", r)
	}
	// the serial of the SOA is the generation
	if r := ask(t, addr, "udp", "gone.lab.internal", dns.TypeA); soaOf(r) == nil || soaOf(r).Serial != 8 {
		t.Errorf("%v", r)
	}
}

// The zones and the reverse names follow the devices' addresses with every observation; a generation that changes
// nothing else keeps the upstream answers in the cache (a zone's names are answered before it and never enter it),
// and one that changes anything else still drops them.
func TestANewGenerationThatOnlyMovesADeviceNameKeepsTheCache(t *testing.T) {
	up := &fakeUpstream{answer: okAnswer(aRecord("example.test.", "203.0.113.10", 300))}
	s := New(Options{Upstream: up})
	s.SetConfig(zoneConfig())
	askFrom(t, s, "10.10.0.5", "example.test", dns.TypeA)
	askFrom(t, s, "10.10.0.5", "kamera-flur-1.lab.internal", dns.TypeA)

	next := zoneConfig()
	next.Generation = 8
	(*next.Zones)[0].Records[2].Addresses = []string{"10.10.0.21"}
	(*next.Reverse)[1].Address = "10.10.0.21"
	s.SetConfig(next)
	if r, _ := askFrom(t, s, "10.10.0.5", "kamera-flur-1.lab.internal", dns.TypeA); strings.Join(addrsOf(r), ",") != "10.10.0.21" {
		t.Errorf("the device's new address: %v", r)
	}
	if r, _ := askFrom(t, s, "10.10.0.5", "21.0.10.10.in-addr.arpa", dns.TypePTR); len(r.Answer) != 1 {
		t.Errorf("the new address's reverse name: %v", r)
	}
	if r, _ := askFrom(t, s, "10.10.0.5", "example.test", dns.TypeA); strings.Join(addrsOf(r), ",") != "203.0.113.10" {
		t.Errorf("example.test: %v", r)
	}
	if up.count() != 1 {
		t.Errorf("%d upstream queries, want 1: a new device name dropped the cached answer", up.count())
	}

	// another upstream is a change of its own: the cache goes
	other := zoneConfig()
	other.Generation = 9
	other.Upstream = []string{"192.0.2.54"}
	s.SetConfig(other)
	askFrom(t, s, "10.10.0.5", "example.test", dns.TypeA)
	if up.count() != 2 {
		t.Errorf("%d upstream queries, want 2 after a new upstream", up.count())
	}
	// a restarted API starts its generations anew from its boot time: its first configuration drops the cache (and the
	// reports, which the restarted API no longer knows) although only a name moved
	restarted := zoneConfig()
	restarted.Generation = 1_800_000_000_000
	restarted.Upstream = other.Upstream
	(*restarted.Zones)[0].Records[2].Addresses = []string{"10.10.0.22"}
	s.SetConfig(restarted)
	askFrom(t, s, "10.10.0.5", "example.test", dns.TypeA)
	if up.count() != 3 {
		t.Errorf("%d upstream queries, want 3 after the configuration of a restarted API", up.count())
	}
}

func TestTheNameIsMatchedCaseInsensitivelyAndEchoedAsAsked(t *testing.T) {
	cfg := zoneConfig()
	// a record name that kept its case (the API writes them in lower case) is found as well
	(*cfg.Zones)[0].Records = append((*cfg.Zones)[0].Records, model.DnsStaticEntry{Name: "MQTT.Lab.Internal", Addresses: []string{"10.10.0.6"}})
	up := &fakeUpstream{}
	_, addr := running(t, up, cfg, nil)
	r := ask(t, addr, "udp", "KaMeRa-FlUr-1.LAB.internal", dns.TypeA)
	if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 || r.Answer[0].Header().Name != "KaMeRa-FlUr-1.LAB.internal." ||
		r.Question[0].Name != "KaMeRa-FlUr-1.LAB.internal." {
		t.Errorf("the answer does not carry the name as asked: %v", r)
	}
	r = ask(t, addr, "udp", "NoSuch.LAB.Internal", dns.TypeA)
	if r.Rcode != dns.RcodeNameError || soaOf(r) == nil || soaOf(r).Hdr.Name != "lab.internal." {
		t.Errorf("the SOA is not at the lower-case apex: %v", r)
	}
	if r := ask(t, addr, "udp", "mqtt.lab.INTERNAL", dns.TypeA); strings.Join(addrsOf(r), ",") != "10.10.0.6" {
		t.Errorf("a mixed-case record: %v", r)
	}
	if up.count() != 0 {
		t.Errorf("the upstream was asked: %v", up.calls)
	}
}

// A record whose name cannot be a DNS name (a document that skipped the validation) is left out, so every answer the
// proxy sends can be packed; the rest of the zone is answered.
func TestARecordThatCannotBeADNSNameIsLeftOut(t *testing.T) {
	cfg := zoneConfig()
	long := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 50) + ".lab.internal"
	(*cfg.Zones)[0].Records = append((*cfg.Zones)[0].Records,
		model.DnsStaticEntry{Name: long, Addresses: []string{"10.10.0.7"}},
		model.DnsStaticEntry{Name: strings.Repeat("x", 64) + ".lab.internal", Addresses: []string{"10.10.0.8"}})
	pc := parseConfig(cfg)
	if len(pc.dropped) != 2 {
		t.Errorf("dropped %v", pc.dropped)
	}
	up := &fakeUpstream{}
	_, addr := running(t, up, cfg, nil)
	if r := ask(t, addr, "tcp", "kamera-flur-1.lab.internal", dns.TypeA); strings.Join(addrsOf(r), ",") != "10.10.0.11" {
		t.Errorf("%v", r)
	}
}

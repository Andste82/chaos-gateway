package compiler

import (
	"net/netip"

	"github.com/Andste82/chaos-gateway/internal/domain"
)

// This file is the classification of forwarded connections (plan §2.4, milestone M35b, D43): a connection
// that reaches a target in a local test network through a port forward (forward.go) gets the faults of the
// target, matched with the target as the responder, as the access rules match it (access.go, responderExpr):
// the target's subject stands where the initiator stands for an ordinary connection (the device that owns the
// target address, or for an address no device owns the address and its network), the peer is the destination
// and the target port the port. Device, group, network and global faults apply with the usual specificity and
// winner rules; only the families impairment and mtu do (DNS faults, TLS cases, time faults and DHCP states
// concern what the device asks for itself, and a forward's target lies in no tunnel).
//
// Where it stands in the packet path.
//
//	prerouting (filter, -150)  classify: keyed on the conntrack original tuple, whose ends (the peer and the
//	                           entry address) lie in no test network for a forwarded connection: it returns
//	                           at its guard and never marks one.
//	prerouting (nat, -100)     the DNAT of the forward writes the target into the reply tuple and sets `ct
//	                           status dnat`, on the first packet already.
//	prerouting (filter, -90)   fwd_classify (ForwardClassifyChain): a connection whose destination was
//	                           translated, from outside the test networks (the original source is not in the
//	                           guard set of classify), answered from inside them (the reply source is) goes to
//	                           fwd_classify_lookup. That is a forwarded connection and nothing else: the other
//	                           DNATs of the gateway (the service redirect of M6b, the NTP redirect of M34, the
//	                           TLS redirect) translate connections a device opens, whose original source is
//	                           in the guard set, and classify has classified those already; so no packet is
//	                           classified twice. The chain runs after the DNAT and before the routing decision
//	                           (the end of the hook), so the first packet (a SYN, the first datagram) is
//	                           marked, for its queue and for the PMTU mark the routing reads.
//	                           fwd_classify_lookup writes the direction bit from the device's view (upload is
//	                           what the device sends: the conntrack reply direction), jumps to the MTU lookup
//	                           fwd_classify_pmtu, and looks the connection up like classify does, with the
//	                           responder's keys: `ct reply ip saddr` (the target) where classify has `ct
//	                           original ip saddr`, `ct original ip saddr` (the peer) for the destination,
//	                           `ct reply proto-src` (the target port) for the port, the hostname rules with
//	                           hostLookupResponder.
//
// The elements are those of the initiator's lookup: the same maps (classify's and the MTU lookup's), fed by
// the same tables of the sources, so a target's new address changes elements only (the engine's element
// update, sameFaultStructure). One thing differs: the destination `uplink` does not match the management
// network (its sources and the management interface's subnet) for a forwarded connection, whose peer may
// come from there (plan §2.4, Query.NotUplink, PeerNonUplink of the access rules); the tables of the sources
// do not cut the subnet out, it is the host's. While some fault of a family names the destination `uplink`,
// the responder therefore looks up maps of its own (cls_r…, pmtu_r…), fed by the tables of the same sources
// as responders (domain.World.ResponderTable); otherwise it looks up the initiator's maps.
//
// The chains the elements go to (mark_<id>, the chains of the MTU winners) read the direction from the
// direction bit of the mark while a forward is compiled (directionMatch), not from `ct direction`, so the
// counters (counterUp, counterDown) and the duplication draws follow the device's direction on a forwarded
// connection as on its own: a fault "download 500 ms" delays what reaches the device in both cases. The tc
// class is the mark's, so it follows too. The replies of a management-side forward leave through the
// management interface, which carries the tc tree and the duplication hook while such a forward is compiled
// (tcDevs); an MTU fault in icmp mode reaches them through mirrors of table 101 (pmtuReplyRouting).
//
// Without a compiled forward (none, or only disabled ones) none of this is compiled, and the ruleset, tc and
// the routing are what they were before M35b.

// The chains of the classification of forwarded connections.
const (
	// ForwardClassifyChain is the base chain; ForwardClassifyPriority runs it after the NAT chain of the
	// DNAT (-100) and before the routing decision.
	ForwardClassifyChain    = "fwd_classify"
	ForwardClassifyPriority = -90
	// ForwardLookupChain writes the direction and does the lookups; ForwardPMTUChain is its MTU lookup.
	ForwardLookupChain = "fwd_classify_lookup"
	ForwardPMTUChain   = "fwd_classify_pmtu"
	// responderMapLevel starts the level part of the name of a map of the responder ("cls_rdev_…"), after
	// the base of its family, so the technical view of a device finds its elements as it finds the others.
	responderMapLevel = "r"
)

// responder reports whether forwarded connections are classified: a forward is compiled (an enabled one
// whose entry interface exists).
func (t *Target) responder() bool { return len(t.Forwards) > 0 }

// responderNotUplink is what the destination `uplink` does not match for a forwarded connection besides what
// it never matches (the management sources and, in the three-port topology, the management interface's
// subnet), when the responder needs maps of its own for the family: a forward is compiled and a fault of the
// family names `uplink`. Nil otherwise: the responder looks up the initiator's maps then.
func (t *Target) responderNotUplink(w *domain.World, family string) []netip.Prefix {
	if !t.responder() || !w.SelectsUplink(family) {
		return nil
	}
	peers := t.managementPeers()
	if len(peers) == 0 {
		return nil
	}
	return domain.CollapsePrefixes(peers)
}

// managementPeers are the peers of a forwarded connection that the destination `uplink` does not match, as
// the domain layer's ForwardedQuery.ResponderQuery has them: the management sources and, in the three-port
// topology, the management interface's subnet. In the two-port topology that subnet is the uplink's own, the
// LAN a forward's peers usually come from, and only the allowed sources are left out. Empty when there are
// none.
func (t *Target) managementPeers() []netip.Prefix {
	peers := append([]netip.Prefix(nil), t.Management.Sources...)
	if t.Management.Subnet.IsValid() && !t.twoPort() {
		peers = append(peers, t.Management.Subnet)
	}
	return peers
}

// responderLookups are the four lookup levels in the responder form, on the maps of the levels.
func responderLookups(maps map[string]string) []Rule {
	return []Rule{
		newRule(vmap(concat(ctReplyIP("saddr"), ctOriginalIP("saddr"), meta("l4proto"), ctReply("proto-src")), maps["devdestport"])),
		newRule(vmap(concat(ctReplyIP("saddr"), ctOriginalIP("saddr")), maps["devdest"])),
		newRule(vmap(concat(ctReplyIP("saddr"), meta("l4proto"), ctReply("proto-src")), maps["devport"])),
		newRule(vmap(ctReplyIP("saddr"), maps["dev"])),
	}
}

// responderMaps names the maps of the responder of a family (base: ClassifyMapBase or PMTUMapBase) and adds
// them to the ruleset; nil defs leaves the maps of the initiator (initiator) in place.
func (t *Target) responderMaps(base string, defs []MapDef, initiator map[string]string) map[string]string {
	if defs == nil {
		return initiator
	}
	names := map[string]string{}
	for i, lv := range classifyLevels {
		md := defs[i]
		md.Name = hashMapName(base+responderMapLevel+lv.field, md.KeyType, md.ValueType, md.Flags)
		t.Nft.Maps = append(t.Nft.Maps, md)
		names[lv.field] = md.Name
	}
	return names
}

// compileResponderClassify adds the classification of forwarded connections to the ruleset (see above),
// after the classify chain and the MTU lookup are built: their maps, the chains of their elements and the
// guard set nets of the test networks.
func (t *Target) compileResponderClassify(nets string) {
	if !t.responder() {
		return
	}
	fb := t.faultBuild
	if fb == nil {
		fb = &faultBuild{}
	}
	look := Chain{Name: ForwardLookupChain, Rules: []Rule{
		// the direction of the device: what the peer sends (the original direction) is its download
		newRule(match(ctKey("direction"), "==", "original"), markSet(bitOr(meta("mark"), int64(markDirMaskBits)))),
		newRule(match(ctKey("direction"), "==", "reply"), markSet(bitAnd(meta("mark"), int64(MarkKeepOnDirectionWrite)))),
	}}
	if pb := t.pmtuBuild; pb != nil {
		pmtu := Chain{Name: ForwardPMTUChain, Rules: append([]Rule(nil), pb.rhostRules...)}
		pmtu.Rules = append(pmtu.Rules, responderLookups(t.responderMaps(PMTUMapBase, pb.rmaps, t.PMTUMaps))...)
		t.Nft.Chains = append(t.Nft.Chains, pmtu)
		look.Rules = append(look.Rules, newRule(map[string]any{"jump": map[string]any{"target": ForwardPMTUChain}}))
	}
	look.Rules = append(look.Rules, fb.rhostRules...)
	look.Rules = append(look.Rules, responderLookups(t.responderMaps(ClassifyMapBase, fb.rmaps, t.ClassifyMaps))...)
	t.Nft.Chains = append(t.Nft.Chains, look, Chain{Name: ForwardClassifyChain,
		Base: &BaseChain{Type: "filter", Hook: "prerouting", Prio: ForwardClassifyPriority, Policy: "accept"},
		Rules: []Rule{newRule(ctStatusDNAT(), match(ctOriginalIP("saddr"), "!=", setRef(nets)), eq(ctReplyIP("saddr"), setRef(nets)),
			gotoChain(ForwardLookupChain))}})
}

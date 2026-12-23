package compiler

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// This file is the effective policy of plan §3.2 for the impairment family: it asks the domain
// layer for the winning fault of every source of traffic (domain.World.Table, which applies the
// precedence rules of §2.4 and cuts overlapping selectors into disjoint pieces), gives each winner
// a stable fault id, and turns the result into what the packet path needs:
//
//   - the entries of the four classification maps (interval maps keyed on the conntrack original
//     tuple, plan §3.3), each element jumping to the chain `mark_<id>`;
//   - one chain `mark_<id>` per id that writes the id into the mark and counts the packets in two
//     named counters (upload and download);
//   - the tc tree (tc.go): one class per active (id, direction) with its netem leaf.
//
// Faults of the MTU, DNS, TLS and DHCP families and the tunnel family take no part here: they
// resolve into other mechanisms (pmtu.go, dns.go, tls.go, tunnel.go, dhcpaction.go).

// Problem codes of the fault compiler.
const (
	// CodeCapacityExceeded: more fault ids or tc classes than the mark layout or the class limit
	// of an interface allow (plan §3.3). The problem names the scope that caused it.
	CodeCapacityExceeded = "capacity_exceeded"
	// CodeFaultInvalid: the parameters of a winning fault cannot be turned into a netem
	// configuration. Validation refuses such a fault before it is stored, so this is a defect.
	CodeFaultInvalid = "fault_invalid"
)

// EffectiveFault is a fault or a part of an activated profile that wins for some traffic, in the
// user's terms: the origin of the effective parameters (plan §2.14: the preview names the profile).
// Unlike Fault it also lists the winners that impair nothing (the profile "normal"), and it has one
// entry per winner, not one per device.
type EffectiveFault struct {
	// Key is `layer:id:family`, the entry of Target.Winners.
	Key    string `json:"key"`
	Layer  string `json:"layer"`
	Source string `json:"source"`
	Family string `json:"family"`
	// Profile is the name of the activated profile when this is one of its parts.
	Profile string `json:"profile,omitempty"`
	Scope   string `json:"scope"`
	Summary string `json:"summary"`
}

// Fault is one fault id of the target: a winning fault, per matched device when it has a rate, a
// queue limit or keep order (plan §3.3, D18).
type Fault struct {
	// ID is the 12-bit id written into the mark (1 to 4095; 0 means no fault).
	ID int `json:"id"`
	// Key is what makes the id stable: the layer, the overlay or fault, the family and, for a
	// per-device fault, the device. The same key gets the same id on every compile that is given the
	// previous allocation (Input.FaultIDs).
	Key string `json:"key"`
	// Layer is "overlay" or "config"; Source the UUID of the overlay or of the configured fault.
	Layer  string `json:"layer"`
	Source string `json:"source"`
	// Profile is the name of the activated profile when the fault is one of its parts.
	Profile string `json:"profile,omitempty"`
	// Device is the device this id's queue belongs to; empty when the id is shared by every device
	// the fault matches (and by the addresses no device owns, one queue per scope, plan §2.4).
	Device string `json:"device,omitempty"`
	// Scope describes where the fault applies, for the capacity message and explain.
	Scope string `json:"scope"`
	// Upload and Download are the configurations of the two directions; nil when the fault does not
	// impair that direction (no class exists for it).
	Upload   *Netem `json:"upload,omitempty"`
	Download *Netem `json:"download,omitempty"`
	// CounterUp and CounterDown are the named nft counters of the packets classified into this id. For a
	// tunnel fault, CounterDown is an nft counter (the packets towards the peer, classified in the output
	// hook) and CounterUp the name under which the engine reports the packets the ingress filter of the peer
	// matched: they are counted by tc, not by nft, and the name only keeps the two apart.
	CounterUp   string `json:"counter_up"`
	CounterDown string `json:"counter_down"`
	// Tunnel is set for a fault of family tunnel (plan §2.2.1): it impairs the encrypted UDP of one WireGuard
	// peer. Upload is then the packets from the peer (the IFB tree), Download the packets towards it (the
	// tree of the interfaces).
	Tunnel *TunnelInfo `json:"tunnel,omitempty"`
}

// Coverage is how much of the traffic a fault selects it wins (domain.Cover, summed over the tables of
// every source). The numbers count pieces of the tables, not traffic; they tell "all", "some" and "none"
// apart.
type Coverage struct {
	Matched int `json:"matched"`
	Won     int `json:"won"`
}

// Partial reports whether the fault wins some of the traffic it selects but not all of it.
func (c Coverage) Partial() bool { return c.Won > 0 && c.Won < c.Matched }

// addCoverage adds the coverage of a source's table to the target's.
func (t *Target) addCoverage(tab domain.Table) {
	for k, c := range tab.Coverage {
		if t.Coverage == nil {
			t.Coverage = map[string]Coverage{}
		}
		x := t.Coverage[k]
		x.Matched += c.Matched
		x.Won += c.Won
		t.Coverage[k] = x
	}
}

// winsNothing reports whether the tables say that a fault wins none of the traffic it selects: a fault can
// be the winner of a table entry that no traffic reaches (a level-4 entry below destinations that cover
// every address).
func (t *Target) winsNothing(key string) bool {
	c, ok := t.Coverage[key]
	return ok && c.Won == 0
}

// netem returns the configuration of a direction.
func (f Fault) netem(d Direction) *Netem {
	if d == Download {
		return f.Download
	}
	return f.Upload
}

// faultBuild is what compileFaults hands to compileClassify.
type faultBuild struct {
	maps     []MapDef
	chains   []Chain
	counters []string
	// hostRules are the rules of the faults that name a hostname: they stand in front of the lookup
	// levels of the classify chain (hostnames.go).
	hostRules []Rule
	// rmaps are the lookup maps of the sources as the responders of forwarded connections, nil when
	// the responder form looks up maps; rhostRules the hostname rules in the responder form
	// (forwardfaults.go).
	rmaps      []MapDef
	rhostRules []Rule
}

// faultCounterName names the counter of a fault key and direction. It is derived from the key, not
// from the id, so a counter keeps its name (and its value) while the fault stays the same, however
// ids are renumbered, and a removed fault's counter is deleted with it (plan §3.2).
func faultCounterName(key string, d Direction) string {
	h := sha256.Sum256([]byte(key))
	suffix := "up"
	if d == Download {
		suffix = "down"
	}
	return "fault_" + hex.EncodeToString(h[:5]) + "_" + suffix
}

// directionParams returns the parameters of the two directions of a fault: the flat ones apply to
// both, upload and download give each its own complete set, and a missing direction is unimpaired.
func directionParams(b *model.FaultBody) (up, down *model.NetemParams) {
	if b.Upload != nil || b.Download != nil {
		return b.Upload, b.Download
	}
	flat := model.NetemParams{
		Blackout: b.Blackout, BurstLoss: b.BurstLoss, Corrupt: b.Corrupt, Distribution: b.Distribution,
		Duplicate: b.Duplicate, Flapping: b.Flapping, Jitter: b.Jitter, KeepOrder: b.KeepOrder,
		Latency: b.Latency, Loss: b.Loss, LossCorrelation: b.LossCorrelation, QueueLimit: b.QueueLimit,
		Rate: b.Rate, Reorder: b.Reorder,
	}
	return &flat, &flat
}

// perDevice reports whether a fault gets one id per matched device: it has a rate, an explicit
// queue limit or keep order in some direction (plan §3.3, D18).
func perDevice(p ...*model.NetemParams) bool {
	for _, x := range p {
		if x == nil {
			continue
		}
		if x.Rate != nil || x.QueueLimit != nil || (x.KeepOrder != nil && *x.KeepOrder) {
			return true
		}
	}
	return false
}

// resolvedFault is a winner before it has an id.
type resolvedFault struct {
	cand     domain.Candidate
	up, down *Netem
	perDev   bool
}

// neutral reports whether the fault impairs neither direction: it wins (and masks less specific
// faults) but needs no id and no class.
func (r resolvedFault) neutral() bool { return r.up == nil && r.down == nil }

func baseKey(c domain.Candidate) string { return c.Key() }

func (t *Target) resolveWinner(c domain.Candidate) (resolvedFault, bool) {
	r := resolvedFault{cand: c}
	if c.Impairment == nil {
		return r, true
	}
	pu, pd := directionParams(c.Impairment)
	r.perDev = perDevice(pu, pd)
	for _, x := range []struct {
		p   *model.NetemParams
		dst **Netem
	}{{pu, &r.up}, {pd, &r.down}} {
		if x.p == nil {
			continue
		}
		n, err := netemFrom(x.p)
		if err != nil {
			t.errorf(CodeFaultInvalid, "", "the fault %s has parameters that cannot be compiled: %v", c.ID, err)
			return r, false
		}
		if n.IsNeutral() {
			continue
		}
		*x.dst = &n
	}
	return r, true
}

// assignFaultIDs gives every key a stable id from 1 to MaxID. A key that had an id keeps it. A new
// key takes the lowest id that the previous allocation did not use at all, so an id that was
// just released is not handed to another fault while packets queued under it may still be in
// flight (make-before-break, M8b); only when none is left does it take a released one. The ids in
// retiring are treated as if the previous allocation still used them: their classes are still in the
// kernel (the apply deletes them only after the packets queued in them have left), so a new fault
// must not take one over. ok is false when there are more keys than ids.
func assignFaultIDs(keys []string, prev map[string]int, retiring []int) (ids map[string]int, ok bool) {
	sort.Strings(keys)
	ids = make(map[string]int, len(keys))
	used := map[int]bool{}
	prevUsed := map[int]bool{}
	for _, id := range prev {
		prevUsed[id] = true
	}
	for _, id := range retiring {
		prevUsed[id] = true
	}
	for _, k := range keys {
		if id, had := prev[k]; had && id >= 1 && id <= MarkIDMax && !used[id] {
			ids[k], used[id] = id, true
		}
	}
	next := func(avoidPrev bool) int {
		for id := 1; id <= MarkIDMax; id++ {
			if !used[id] && (!avoidPrev || !prevUsed[id]) {
				return id
			}
		}
		return 0
	}
	for _, k := range keys {
		if _, done := ids[k]; done {
			continue
		}
		id := next(true)
		if id == 0 {
			id = next(false)
		}
		if id == 0 {
			return nil, false
		}
		ids[k], used[id] = id, true
	}
	return ids, true
}

// Limits of the classification maps. A table is limited by domain.MaxTableCells; the tables of all
// sources that differ by MaxCompileCells; the elements of the maps by MaxClassElements.
const (
	MaxCompileCells  = 1 << 15
	MaxClassElements = 1 << 13
	maxClassRows     = 1 << 18
)

// classificationProblem reports capacity_exceeded for a limit of the classification maps.
func (t *Target) classificationProblem(msg string, faults []string) {
	t.Problems = append(t.Problems, Problem{Severity: SevError, Code: CodeCapacityExceeded, Message: msg, Faults: faults})
}

// sourceName describes a source of traffic for messages.
func sourceName(idx *domain.Index, s domain.Source) string {
	switch {
	case s.Device != "":
		if d, ok := idx.Devices[s.Device]; ok && d.Name != "" {
			return "device " + d.Name
		}
		return "device " + s.Device
	case len(s.Addrs) > 0:
		return "the source " + s.Addrs[0].String()
	case len(s.Ranges) > 0:
		return "the addresses " + s.Ranges[0].String()
	}
	return "a source"
}

// compileFaults resolves the winning impairment faults and builds the classification maps, the
// per-id chains with their counters and the tc tree.
func (t *Target) compileFaults(in Input, idx *domain.Index) {
	t.faultBuild = &faultBuild{}
	cfg := in.Config
	if !domain.IsNormalized(cfg) {
		n, errs := domain.Normalize(cfg)
		if len(errs) > 0 {
			return // a configuration with dangling references has no faults to resolve
		}
		cfg = n
	}
	w, err := domain.NewWorld(cfg, in.Overlays)
	if err != nil {
		t.errorf(CodeFaultInvalid, "", "faults cannot be resolved: %v", err)
		return
	}
	identity := domain.Identity{}
	if in.Identity != nil {
		identity = *in.Identity
	}
	sources := w.Sources(identity)
	t.keepHostSets(w.HostnameSelectors())
	t.compilePMTU(in, w, sources, idx)
	if t.HasErrors() {
		return
	}
	t.compileDNS(w, sources, idx)
	t.compileTLS(w, sources, identity, idx)
	t.compileNTP(in, w, sources, idx)

	// ---- pass 1: the winner of every entry of every source's table, and the keys they need ----
	tables := make([]domain.Table, len(sources))
	winners := map[string]resolvedFault{} // by base key
	entryKey := make([][]string, len(sources))
	keySet := map[string]bool{}
	faults := map[string]*Fault{}
	// register gives the winner of an entry (or of a hostname selector) its id key: the key of the
	// fault, with the device when each device has a queue of its own, "" for a winner that impairs
	// nothing. ok is false when the winner cannot be compiled.
	register := func(c domain.Candidate, src domain.Source) (key string, ok bool) {
		bk := baseKey(c)
		r, seen := winners[bk]
		if !seen {
			if r, ok = t.resolveWinner(c); !ok {
				return "", false
			}
			winners[bk] = r
		}
		if r.neutral() {
			return "", true
		}
		key = bk
		device := ""
		if r.perDev {
			device = src.Device
			if device == "" {
				device = "shared"
			}
			key += "@" + device
			if device == "shared" {
				device = ""
			}
		}
		if !keySet[key] {
			keySet[key] = true
			c := r.cand
			faults[key] = &Fault{Key: key, Layer: string(c.Layer), Source: c.ID, Profile: c.ProfileName, Device: device,
				Scope: describeScope(idx, c.Scope), Upload: r.up, Download: r.down,
				CounterUp: faultCounterName(key, Upload), CounterDown: faultCounterName(key, Download)}
		}
		return key, true
	}
	cells := 0
	// table builds the table of a source (as the responder of forwarded connections with notUplink) and
	// registers the winners of its entries; ok is false when it cannot be built (the problem is reported)
	table := func(src domain.Source, notUplink []netip.Prefix) (tab domain.Table, keys []string, ok bool) {
		var err error
		if notUplink != nil {
			tab, err = w.ResponderTable(src, domain.FamilyImpairment, notUplink)
		} else {
			tab, err = w.Table(src, domain.FamilyImpairment)
		}
		if err != nil {
			var big *domain.TableTooLargeError
			if errors.As(err, &big) {
				t.classificationProblem(fmt.Sprintf("the faults of %s select so many different destinations and ports that the classification maps would need more than %d cells; remove some of the faults that name a destination or ports", sourceName(idx, src), domain.MaxTableCells), big.Faults)
				return tab, nil, false
			}
			t.errorf(CodeFaultInvalid, "", "the table of a source cannot be built: %v", err)
			return tab, nil, false
		}
		if cells += tab.Cells; cells > MaxCompileCells {
			t.classificationProblem(fmt.Sprintf("the classification of all sources needs more than %d cells (the work of the tables that differ); remove some of the faults that name a destination or ports", MaxCompileCells), nil)
			return tab, nil, false
		}
		keys = make([]string, len(tab.Entries))
		for j, e := range tab.Entries {
			if e.Winner == nil {
				continue
			}
			key, ok := register(*e.Winner, src)
			if !ok {
				return tab, nil, false
			}
			keys[j] = key
		}
		return tab, keys, true
	}
	for i, src := range sources {
		tab, keys, ok := table(src, nil)
		if !ok {
			return
		}
		tables[i] = tab
		t.addCoverage(tab)
		entryKey[i] = keys
	}
	hostRules, ok := t.hostFaultRules(tables, sources, register)
	if !ok {
		return
	}
	// the tables of the sources as the responders of forwarded connections, where the destination
	// `uplink` does not select the management network (forwardfaults.go); nil when they are the tables
	// above
	var rtables []domain.Table
	var rEntryKey [][]string
	if notUplink := t.responderNotUplink(w, domain.FamilyImpairment); notUplink != nil {
		rtables, rEntryKey = make([]domain.Table, len(sources)), make([][]string, len(sources))
		for i, src := range sources {
			tab, keys, ok := table(src, notUplink)
			if !ok {
				return
			}
			rtables[i], rEntryKey[i] = tab, keys
		}
	}

	// ---- tunnel faults: their own family, resolved per tunnel ----
	tunWinners := map[string]EffectiveFault{}
	if !t.resolveTunnelFaults(in, w, faults, keySet, tunWinners) {
		return
	}
	for k := range winners {
		if !t.winsNothing(k) {
			t.Winners = append(t.Winners, k)
		}
	}
	for k, e := range tunWinners {
		t.Winners = append(t.Winners, k)
		t.Effective = append(t.Effective, e) // the preview lists the tunnel faults, too
	}
	sort.Strings(t.Winners)
	for k, r := range winners {
		if t.winsNothing(k) {
			continue
		}
		c := r.cand
		t.Effective = append(t.Effective, EffectiveFault{Key: k, Layer: string(c.Layer), Source: c.ID, Family: c.Family,
			Profile: c.ProfileName, Scope: describeScope(idx, c.Scope), Summary: c.Summary()})
	}
	sort.Slice(t.Effective, func(i, j int) bool { return t.Effective[i].Key < t.Effective[j].Key })

	// ---- stable ids -------------------------------------------------------------------------
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	ids, ok := assignFaultIDs(keys, in.FaultIDs, in.RetiringIDs)
	if !ok {
		t.capacityProblem(faults, fmt.Sprintf("%d faults need an id each, the mark layout has %d", len(keys), MarkIDMax), func(f *Fault) int { return 1 })
		return
	}
	t.FaultIDs = ids
	for k, f := range faults {
		f.ID = ids[k]
		t.Faults = append(t.Faults, *f)
	}
	sort.Slice(t.Faults, func(i, j int) bool { return t.Faults[i].ID < t.Faults[j].ID })

	// ---- the tc tree and its capacity -------------------------------------------------------
	t.compileTC(in)
	if t.HasErrors() {
		return
	}

	// ---- the classification maps ------------------------------------------------------------
	t.compileClassification(sources, tables, entryKey, hostRules, rtables, rEntryKey)
}

// compileTC builds the classes of the active (id, direction)s and checks the class limit of an
// interface. The classes of the tunnel faults towards the peer are classes of the interfaces' tree like
// the others; the ones from the peer are the tree of the IFB device (tunnel.go).
func (t *Target) compileTC(in Input) {
	// mainClass reports whether the direction of the fault is a class of the interfaces' tree
	mainClass := func(f Fault, d Direction) bool {
		if f.netem(d) == nil {
			return false
		}
		return f.Tunnel == nil || d == Download
	}
	classes := 0
	for _, f := range t.Faults {
		for _, d := range []Direction{Upload, Download} {
			if mainClass(f, d) {
				classes++
			}
		}
	}
	// the IFB tree first: it needs the ids, and a fault of it that does not fit is reported before the rest
	ifbTC, ok := t.compileTunnelTC(in)
	if !ok {
		return
	}
	if ifbTC != nil {
		t.IFB = &IFBTarget{Dev: IFBDev, Uplink: t.Uplink.Name, TC: ifbTC}
		t.Interfaces = append(t.Interfaces, IFBDev)
		sort.Strings(t.Interfaces)
	}
	if classes == 0 {
		return
	}
	limit := EffectiveClassLimit(in.ClassLimit)
	// every interface carries the default class and one class per active (id, direction)
	if classes+1 > limit {
		byKey := map[string]*Fault{}
		for i := range t.Faults {
			byKey[t.Faults[i].Key] = &t.Faults[i]
		}
		t.capacityProblem(byKey, fmt.Sprintf("%d classes (one per active fault id and direction, plus the default) exceed the limit of %d per interface", classes+1, limit), func(f *Fault) int {
			n := 0
			for _, d := range []Direction{Upload, Download} {
				if mainClass(*f, d) {
					n++
				}
			}
			return n
		})
		return
	}
	budget := in.QueueBudget
	if budget <= 0 {
		budget = DefaultQueueBudget
	}
	tc := &TCTarget{Devs: t.tcDevs()}
	for i := range t.Faults {
		f := &t.Faults[i]
		for _, d := range []Direction{Upload, Download} {
			if !mainClass(*f, d) {
				continue
			}
			n := f.netem(d)
			cfg := *n
			if !cfg.LimitExplicit {
				cfg.Limit = computedLimit(cfg, classes, budget)
			}
			// the fault keeps the configuration that is actually written
			if d == Upload {
				f.Upload = &cfg
			} else {
				f.Download = &cfg
			}
			class := TCClass{ID: f.ID, Dir: d, Minor: classMinor(f.ID, d), Mark: MarkOf(f.ID, d), Netem: cfg}
			if cfg.Flapping != nil {
				class.FlapKey = FlapKey(f.Key, d)
				class.Down = in.FlapPhase != nil && in.FlapPhase(class.FlapKey, *cfg.Flapping)
			}
			tc.Classes = append(tc.Classes, class)
		}
	}
	if len(tc.Devs) > 0 {
		t.TC = tc
		if tc.HasDup() {
			t.DupDevs = append([]string(nil), tc.Devs...)
		}
	}
}

// FlapKey names the flapping of a fault in one direction: the key of the fault without the device
// (a per-device fault flaps in step on all of its devices) and the direction.
func FlapKey(faultKey string, d Direction) string {
	if i := strings.LastIndex(faultKey, "@"); i >= 0 {
		faultKey = faultKey[:i]
	}
	return faultKey + "|" + d.String()
}

// capacityProblem reports capacity_exceeded with the scope that caused it: the fault that needs
// the most (by weight), and the others that share the blame.
func (t *Target) capacityProblem(faults map[string]*Fault, what string, weight func(*Fault) int) {
	var all []*Fault
	for _, f := range faults {
		all = append(all, f)
	}
	sort.Slice(all, func(i, j int) bool {
		wi, wj := weight(all[i]), weight(all[j])
		if wi != wj {
			return wi > wj
		}
		return all[i].Key < all[j].Key
	})
	// group by the fault that makes the ids: a per-device fault of a network is one cause
	type cause struct {
		source, scope string
		n             int
	}
	var causes []cause
	seen := map[string]int{}
	for _, f := range all {
		i, ok := seen[f.Source]
		if !ok {
			i = len(causes)
			seen[f.Source] = i
			causes = append(causes, cause{source: f.Source, scope: f.Scope})
		}
		causes[i].n += weight(f)
	}
	sort.SliceStable(causes, func(i, j int) bool { return causes[i].n > causes[j].n })
	p := Problem{Severity: SevError, Code: CodeCapacityExceeded}
	if len(causes) > 0 {
		p.Scope = causes[0].scope
		p.Message = fmt.Sprintf("%s; most of them from the fault on %s (%d)", what, causes[0].scope, causes[0].n)
		for _, c := range causes {
			p.Faults = append(p.Faults, c.source)
		}
	} else {
		p.Message = what
	}
	t.Problems = append(t.Problems, p)
}

// describeScope names a scope for messages: "device esp32-42", "network IoT", "global".
func describeScope(idx *domain.Index, s model.Scope) string {
	name := func(ref *model.Ref, names func(string) (string, bool)) string {
		if n, ok := names(strings.ToLower(*ref)); ok && n != "" {
			return n
		}
		return *ref
	}
	switch {
	case s.Device != nil:
		return "device " + name(s.Device, func(id string) (string, bool) {
			if d, ok := idx.Devices[id]; ok {
				return d.Name, true
			}
			return "", false
		})
	case s.Group != nil:
		return "group " + name(s.Group, func(id string) (string, bool) { n, ok := idx.Groups[id]; return n, ok })
	case s.Network != nil:
		return "network " + name(s.Network, func(id string) (string, bool) {
			if n, ok := idx.Networks[id]; ok {
				return n.Name, true
			}
			return "", false
		})
	case s.RemoteNetwork != nil:
		r := s.RemoteNetwork
		switch {
		case r.Cidr != nil:
			return "remote network " + *r.Cidr
		case r.Client != nil:
			return "remote network of client " + *r.Client
		case r.Link != nil:
			return "remote network of link " + *r.Link
		}
		return "remote network"
	case s.Global != nil:
		return "global"
	}
	return "unknown scope"
}

// ---- the classification maps -----------------------------------------------------------------

// aspan is an inclusive range of IPv4 addresses as numbers.
type aspan struct{ lo, hi uint64 }

func addrNum(a netip.Addr) uint64 {
	b := a.As4()
	return uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])
}

func numAddr(n uint64) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
}

const addrSpace = uint64(1) << 32

// partitionSources gives every source the addresses it classifies, as disjoint spans. The lookup
// maps are interval maps, which cannot hold overlapping elements, so the claims of the sources
// are resolved here: a device's own address beats a range that identifies a device, a smaller range
// beats a larger one (the same order as Identity.OwnerOf), and any device beats the stretches of
// addresses that no device owns. The result is indexed like sources.
func partitionSources(sources []domain.Source) [][]aspan {
	type item struct {
		s    aspan
		rank uint64
		src  int
	}
	var ranges []item
	exact := map[uint64]int{}
	for i, s := range sources {
		for _, a := range s.Addrs {
			if a.Is4() {
				if _, taken := exact[addrNum(a)]; !taken {
					exact[addrNum(a)] = i
				}
			}
		}
		for _, r := range s.Ranges {
			sp := aspan{addrNum(r.First), addrNum(r.Last)}
			rank := uint64(1) << 40 // a stretch that no device owns
			if s.Device != "" {
				rank = uint64(2)<<40 + (addrSpace - (sp.hi - sp.lo + 1)) // the smaller the range, the higher
			}
			ranges = append(ranges, item{sp, rank, i})
		}
	}
	out := make([][]aspan, len(sources))

	// elementary pieces of the ranges
	cutSet := map[uint64]bool{}
	for _, it := range ranges {
		cutSet[it.s.lo] = true
		if it.s.hi+1 < addrSpace {
			cutSet[it.s.hi+1] = true
		}
	}
	cuts := make([]uint64, 0, len(cutSet))
	for c := range cutSet {
		cuts = append(cuts, c)
	}
	sort.Slice(cuts, func(i, j int) bool { return cuts[i] < cuts[j] })
	exactAddrs := make([]uint64, 0, len(exact))
	for a := range exact {
		exactAddrs = append(exactAddrs, a)
	}
	sort.Slice(exactAddrs, func(i, j int) bool { return exactAddrs[i] < exactAddrs[j] })

	for ci, lo := range cuts {
		hi := addrSpace - 1
		if ci+1 < len(cuts) {
			hi = cuts[ci+1] - 1
		}
		best := -1
		for k, it := range ranges {
			if it.s.lo <= lo && hi <= it.s.hi && (best < 0 || it.rank > ranges[best].rank || it.rank == ranges[best].rank && it.src < ranges[best].src) {
				best = k
			}
		}
		if best < 0 {
			continue
		}
		owner := ranges[best].src
		// the exact addresses inside the piece belong to their own devices: cut them out
		start := lo
		first := sort.Search(len(exactAddrs), func(i int) bool { return exactAddrs[i] >= lo })
		for k := first; k < len(exactAddrs) && exactAddrs[k] <= hi; k++ {
			a := exactAddrs[k]
			if a > start {
				out[owner] = append(out[owner], aspan{start, a - 1})
			}
			start = a + 1
		}
		if start <= hi {
			out[owner] = append(out[owner], aspan{start, hi})
		}
	}
	for a, i := range exact {
		out[i] = append(out[i], aspan{a, a})
	}
	for i := range out {
		out[i] = mergeAspans(out[i])
	}
	return out
}

// mergeAspans sorts spans and joins the ones that touch.
func mergeAspans(in []aspan) []aspan {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool { return in[i].lo < in[j].lo })
	out := []aspan{in[0]}
	for _, s := range in[1:] {
		last := &out[len(out)-1]
		if s.lo <= last.hi+1 {
			if s.hi > last.hi {
				last.hi = s.hi
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// clsRow is one element of a classification map before the sources are merged.
type clsRow struct {
	level int
	src   aspan
	dest  *aspan
	port  *domain.PortSel
	id    int
}

func (r clsRow) rest() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d|%d", r.level, r.id)
	if r.dest != nil {
		fmt.Fprintf(&b, "|%d-%d", r.dest.lo, r.dest.hi)
	}
	if r.port != nil {
		fmt.Fprintf(&b, "|%s", r.port)
	}
	return b.String()
}

// rtables and rEntryKey are the tables of the sources as the responders of forwarded connections and
// the keys of their entries, nil when the responder form looks up the maps of tables (forwardfaults.go).
func (t *Target) compileClassification(sources []domain.Source, tables []domain.Table, entryKey [][]string, hostRules []hostRule, rtables []domain.Table, rEntryKey [][]string) {
	idOf := func(tables []domain.Table, entryKey [][]string) func(i, j int) (int, bool) {
		return func(i, j int) (int, bool) {
			if tables[i].Entries[j].Winner == nil {
				return 0, false
			}
			id := 0
			if k := entryKey[i][j]; k != "" {
				id = t.FaultIDs[k]
			}
			return id, true
		}
	}
	byLevel, needZero, ok := t.classElements(sources, tables, idOf(tables, entryKey), MarkChainName)
	if !ok {
		return
	}
	t.faultBuild.maps = classMapDefs(byLevel)
	if rtables != nil {
		rByLevel, _, ok := t.classElements(sources, rtables, idOf(rtables, rEntryKey), MarkChainName)
		if !ok {
			return
		}
		t.faultBuild.rmaps = classMapDefs(rByLevel)
		// the chain of id 0 is there while the responder maps are, whatever their elements name: a
		// target's new address changes elements only
		needZero = true
	}

	// the rules of the hostname faults, in front of the lookup levels (hostnames.go), in both forms
	// while a forward is compiled
	responder := t.responder()
	for _, hr := range hostRules {
		target := MarkChainName(0)
		if hr.key == "" {
			needZero = true
		} else {
			target = MarkChainName(t.FaultIDs[hr.key])
		}
		t.faultBuild.hostRules = append(t.faultBuild.hostRules, newRule(append(append([]any(nil), hr.expr...), gotoChain(target))...))
		if responder {
			t.faultBuild.rhostRules = append(t.faultBuild.rhostRules, newRule(append(append([]any(nil), hr.rexpr...), gotoChain(target))...))
		}
	}

	// the per-id chains and their counters
	if needZero {
		t.faultBuild.chains = append(t.faultBuild.chains, markChain(0, "", "", 0, 0, responder))
	}
	for _, f := range t.Faults {
		if f.Tunnel != nil {
			continue // a tunnel fault is classified by the output hook (tunnel.go), not by the lookup chain
		}
		var dupUp, dupDown float64
		if f.Upload != nil {
			dupUp = f.Upload.Duplicate
		}
		if f.Download != nil {
			dupDown = f.Download.Duplicate
		}
		t.faultBuild.chains = append(t.faultBuild.chains, markChain(f.ID, f.CounterUp, f.CounterDown, dupUp, dupDown, responder))
		t.faultBuild.counters = append(t.faultBuild.counters, f.CounterUp, f.CounterDown)
	}
	sort.Strings(t.faultBuild.counters)
}

// classMapDefs turns the elements of the four lookup levels into map definitions, one per level, in
// the order of classifyLevels. The caller names them.
func classMapDefs(byLevel map[int][]MapElement) []MapDef {
	var out []MapDef
	for _, lv := range classifyLevels {
		out = append(out, MapDef{KeyType: lv.key, ValueType: "verdict", Flags: []string{"interval"}, Elements: byLevel[lv.level]})
	}
	return out
}

// classElements turns the tables of the sources into the elements of the four lookup levels:
// the rows of every entry for every address span of its source, merged where sources with the same
// entries touch, checked against the limits of the maps. idOf gives the entry (source i, entry j) the
// number whose chain it goes to, or false for an entry that has none; chainOf names that chain.
// needZero reports that some entry has the number 0 (an impairing winner that impairs nothing). ok is
// false when a limit was exceeded; the problem is reported.
func (t *Target) classElements(sources []domain.Source, tables []domain.Table, idOf func(i, j int) (int, bool), chainOf func(id int) string) (byLevel map[int][]MapElement, needZero, ok bool) {
	spans := partitionSources(sources)
	var rows []clsRow
	for i, tab := range tables {
		for j, e := range tab.Entries {
			id, has := idOf(i, j)
			if !has {
				continue
			}
			if id == 0 {
				needZero = true
			}
			var dest *aspan
			if e.Dest != nil {
				dest = &aspan{addrNum(e.Dest.First), addrNum(e.Dest.Last)}
			}
			var port *domain.PortSel
			if e.Port != nil {
				p := *e.Port
				port = &p
			}
			for _, s := range spans[i] {
				rows = append(rows, clsRow{level: e.Level, src: s, dest: dest, port: port, id: id})
			}
			if len(rows) > maxClassRows {
				t.classificationProblem(fmt.Sprintf("the classification maps would need more than %d elements before they are merged; remove some of the faults that name a destination or ports", maxClassRows), nil)
				return nil, false, false
			}
		}
	}
	// sources with the same entries and touching addresses become one element
	groups := map[string][]clsRow{}
	var order []string
	for _, r := range rows {
		k := r.rest()
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	var merged []clsRow
	for _, k := range order {
		g := groups[k]
		sort.Slice(g, func(i, j int) bool { return g[i].src.lo < g[j].src.lo })
		cur := g[0]
		for _, r := range g[1:] {
			if r.src.lo <= cur.src.hi+1 {
				if r.src.hi > cur.src.hi {
					cur.src.hi = r.src.hi
				}
				continue
			}
			merged = append(merged, cur)
			cur = r
		}
		merged = append(merged, cur)
	}

	if len(merged) > MaxClassElements {
		t.classificationProblem(fmt.Sprintf("the classification maps would need %d elements, the limit is %d; remove some of the faults that name a destination or ports", len(merged), MaxClassElements), nil)
		return nil, false, false
	}
	sort.Slice(merged, func(i, j int) bool {
		a, b := merged[i], merged[j]
		if a.level != b.level {
			return a.level < b.level
		}
		if a.src.lo != b.src.lo {
			return a.src.lo < b.src.lo
		}
		if a.dest != nil && b.dest != nil && a.dest.lo != b.dest.lo {
			return a.dest.lo < b.dest.lo
		}
		if a.port != nil && b.port != nil && *a.port != *b.port {
			return portSelLess(*a.port, *b.port)
		}
		return a.id < b.id
	})
	byLevel = map[int][]MapElement{}
	for _, r := range merged {
		byLevel[r.level] = append(byLevel[r.level], MapElement{Key: clsKey(r), Value: chainOf(r.id)})
	}
	return byLevel, needZero, true
}

func portSelLess(a, b domain.PortSel) bool {
	order := func(p string) int {
		switch p {
		case "tcp":
			return 0
		case "udp":
			return 1
		}
		return 2
	}
	if a.Proto != b.Proto {
		return order(a.Proto) < order(b.Proto)
	}
	if a.From != b.From {
		return a.From < b.From
	}
	return a.To < b.To
}

// clsKey renders the key of a classification element in the canonical form nft prints it in:
// "a . b . proto . port" with an address as itself, a prefix when the range is one, "first-last"
// otherwise, and a port range as "first-last".
func clsKey(r clsRow) string {
	parts := []string{fmtAddrSpan(r.src)}
	if r.dest != nil {
		parts = append(parts, fmtAddrSpan(*r.dest))
	}
	if r.port != nil {
		proto, lo, hi := r.port.Proto, r.port.From, r.port.To
		if proto == "icmp" {
			lo, hi = 0, 65535
		}
		parts = append(parts, proto, fmtPortRange(lo, hi))
	}
	return strings.Join(parts, " . ")
}

func fmtPortRange(lo, hi int) string {
	if lo == hi {
		return fmt.Sprint(lo)
	}
	return fmt.Sprintf("%d-%d", lo, hi)
}

// fmtAddrSpan is nft's own rendering of an interval: a single address, a prefix when the range is
// exactly one, else "first-last".
func fmtAddrSpan(s aspan) string {
	if s.lo == s.hi {
		return numAddr(s.lo).String()
	}
	size := s.hi - s.lo + 1
	if size&(size-1) == 0 && s.lo%size == 0 {
		bits := 32
		for n := size; n > 1; n >>= 1 {
			bits--
		}
		return fmt.Sprintf("%s/%d", numAddr(s.lo), bits)
	}
	return numAddr(s.lo).String() + "-" + numAddr(s.hi).String()
}

package compiler

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/executor"
)

// This file is a small interpreter of the compiled prerouting hook for the tests of faults on forwarded
// connections (M35b): it sends a packet of a connection through every base chain of the hook in the order of
// their priorities, the NAT chain on the first packet of a connection only, as the kernel does, and reports the
// packet mark, the named counters that counted it and what the NAT did to the connection. It knows the
// expressions and statements the compiler writes into these chains; one it does not know fails the test with
// the expression, so a new kind of rule is added here instead of being skipped silently.
//
// The model of conntrack: a connection has the tuples of both directions. Before the NAT chain has seen the
// first packet the reply tuple is the inverse of the original one (a forwarded connection's reply source is
// still the entry address); the NAT chain's DNAT rewrites the reply tuple to the target and sets `ct status
// dnat`. The destination of every packet of the original direction is rewritten at the priority of the NAT
// (-100), so a chain after it sees the target in `ip daddr`. The routing decision follows the whole hook.

// nftConn is a connection as conntrack holds it.
type nftConn struct {
	proto                  string
	origSrc, origDst       netip.Addr
	origSport, origDport   int
	replySrc, replyDst     netip.Addr
	replySport, replyDport int
	ctmark                 uint32
	dnat, natDone, replied bool
}

// newConn is a new connection from src:sport to dst:dport.
func newConn(proto, src string, sport int, dst string, dport int) *nftConn {
	s, d := netip.MustParseAddr(src), netip.MustParseAddr(dst)
	return &nftConn{proto: proto, origSrc: s, origDst: d, origSport: sport, origDport: dport,
		replySrc: d, replyDst: s, replySport: dport, replyDport: sport}
}

// nftPacket is one packet of a connection.
type nftPacket struct {
	dir      string // original or reply
	src, dst netip.Addr
	sport    int
	dport    int
	iif      string
	mark     uint32
	rnd      int64
}

// nftOutcome is what the hook did to a packet.
type nftOutcome struct {
	Mark     uint32
	Counters []string
	Dropped  bool
}

// ID, Download, Dup and PMTUIndex read the parts of the mark (plan §3.3).
func (o nftOutcome) ID() int        { return int(o.Mark>>MarkIDShift) & MarkIDMax }
func (o nftOutcome) Download() bool { return o.Mark&(uint32(1)<<MarkDirectionBit) != 0 }
func (o nftOutcome) Dup() bool      { return o.Mark&MarkDupBit != 0 }
func (o nftOutcome) PMTUIndex() int { return int((o.Mark & PMTUMarkMask) >> PMTUMarkShift) }
func (o nftOutcome) Counted(n string) bool {
	for _, c := range o.Counters {
		if c == n {
			return true
		}
	}
	return false
}

type nftEval struct {
	t      *testing.T
	tg     *Target
	chains map[string]Chain
	sets   map[string][]string
	maps   map[string]MapDef
	// local are the addresses of the gateway's interfaces (`fib daddr . iif type local`)
	local map[string][]netip.Addr
}

// newEval prepares the interpreter for a target; the rules are read in their JSON form, as nft gets them.
func newEval(t *testing.T, tg *Target) *nftEval {
	t.Helper()
	e := &nftEval{t: t, tg: tg, chains: map[string]Chain{}, sets: map[string][]string{}, maps: map[string]MapDef{},
		local: map[string][]netip.Addr{}}
	for _, c := range tg.Nft.AllChains() {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		var cc Chain
		if err := json.Unmarshal(raw, &cc); err != nil {
			t.Fatal(err)
		}
		e.chains[c.Name] = cc
	}
	for _, s := range tg.Nft.Sets {
		e.sets[s.Name] = append([]string(nil), s.Elements...)
	}
	for _, m := range tg.Nft.Maps {
		e.maps[m.Name] = m
	}
	for _, b := range tg.Bridges {
		e.local[b.Name] = append(e.local[b.Name], b.Address.Addr())
	}
	if tg.Uplink.Addr.IsValid() {
		e.local[tg.Uplink.Name] = append(e.local[tg.Uplink.Name], tg.Uplink.Addr.Addr())
	}
	// the management interface's own address in the host of the fixture (testbedHost)
	if a := netip.MustParseAddr("192.168.56.1"); tg.Management.Name != "" && tg.Management.Subnet.Contains(a) {
		e.local[tg.Management.Name] = append(e.local[tg.Management.Name], a)
	}
	return e
}

// baseChains are the base chains of the prerouting hook in the order the kernel runs them.
func (e *nftEval) baseChains() []Chain {
	var out []Chain
	for _, c := range e.chains {
		if c.Base != nil && c.Base.Hook == "prerouting" {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Base.Prio != out[j].Base.Prio {
			return out[i].Base.Prio < out[j].Base.Prio
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// natPriority is NF_IP_PRI_NAT_DST: where the destination of the original direction is rewritten.
const natPriority = -100

// send sends one packet of the connection in the direction dir ("original" or "reply"), arriving on iif.
// rnd is the value of `numgen random` for the packet.
func (e *nftEval) send(c *nftConn, dir, iif string, rnd int64) nftOutcome {
	e.t.Helper()
	p := &nftPacket{dir: dir, iif: iif, rnd: rnd}
	if dir == "original" {
		p.src, p.dst, p.sport, p.dport = c.origSrc, c.origDst, c.origSport, c.origDport
	} else {
		p.src, p.dst, p.sport, p.dport = c.replySrc, c.replyDst, c.replySport, c.replyDport
	}
	out := nftOutcome{}
	for _, b := range e.baseChains() {
		if b.Base.Prio >= natPriority && dir == "original" && c.dnat {
			// the NAT binding rewrites the destination of every packet of the original direction
			p.dst, p.dport = c.replySrc, c.replySport
		}
		if b.Base.Type == "nat" {
			if c.natDone || dir != "original" {
				continue
			}
			v := e.run(b.Name, c, p, &out, 0)
			c.natDone = true
			if c.dnat {
				p.dst, p.dport = c.replySrc, c.replySport
			}
			if v == "drop" {
				out.Dropped = true
				break
			}
			continue
		}
		if v := e.run(b.Name, c, p, &out, 0); v == "drop" {
			out.Dropped = true
			break
		}
	}
	if dir == "original" && !c.natDone {
		c.natDone = true
	}
	if dir == "reply" {
		c.replied = true
	}
	out.Mark = p.mark
	return out
}

// run runs a chain; it returns accept, drop or return (the end of the chain).
func (e *nftEval) run(name string, c *nftConn, p *nftPacket, out *nftOutcome, depth int) string {
	e.t.Helper()
	if depth > 16 {
		e.t.Fatalf("the chains loop at %s", name)
	}
	ch, ok := e.chains[name]
	if !ok {
		e.t.Fatalf("no chain %s", name)
	}
	for _, r := range ch.Rules {
		kind, target := e.rule(r, c, p, out)
		switch kind {
		case "":
		case "jump":
			if v := e.run(target, c, p, out, depth+1); v == "accept" || v == "drop" {
				return v
			}
		case "goto":
			return e.run(target, c, p, out, depth+1)
		default:
			return kind
		}
	}
	return "return"
}

// rule evaluates a rule: the kind of verdict ("" to go on with the next rule) and the chain of a jump or goto.
func (e *nftEval) rule(r Rule, c *nftConn, p *nftPacket, out *nftOutcome) (string, string) {
	e.t.Helper()
	for _, x := range r.Expr {
		m, ok := x.(map[string]any)
		if !ok || len(m) != 1 {
			e.t.Fatalf("the interpreter does not know the statement %s", jsOf(x))
		}
		for k, v := range m {
			switch k {
			case "match":
				mm := v.(map[string]any)
				if !e.match(mm["op"].(string), mm["left"], mm["right"], c, p) {
					return "", ""
				}
			case "mangle":
				mm := v.(map[string]any)
				key := mm["key"].(map[string]any)
				val := e.num(e.value(mm["value"], c, p))
				switch {
				case isKey(key, "meta", "mark"):
					p.mark = uint32(val)
				case isKey(key, "ct", "mark"):
					c.ctmark = uint32(val)
				default:
					// another header field (the MSS of a clamp): it does not change the classification
				}
			case "counter":
				if s, ok := v.(string); ok {
					out.Counters = append(out.Counters, s)
				}
			case "last", "log", "notrack":
			case "vmap":
				mm := v.(map[string]any)
				key := e.value(mm["key"], c, p)
				name := strings.TrimPrefix(mm["data"].(string), "@")
				md, ok := e.maps[name]
				if !ok {
					e.t.Fatalf("no map %s", name)
				}
				for _, el := range md.Elements {
					if e.elementMatches(key, el.Key) {
						return "goto", el.Value
					}
				}
				return "", ""
			case "jump", "goto":
				return k, v.(map[string]any)["target"].(string)
			case "return", "accept", "drop", "continue":
				if k == "continue" {
					continue
				}
				return k, ""
			case "reject":
				return "drop", ""
			case "dnat":
				e.dnat(v.(map[string]any), c, p)
			case "masquerade", "snat":
			default:
				e.t.Fatalf("the interpreter does not know the statement %s", jsOf(x))
			}
		}
	}
	return "", ""
}

func isKey(m map[string]any, kind, key string) bool {
	inner, ok := m[kind].(map[string]any)
	return ok && inner["key"] == key
}

func jsOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// dnat applies a DNAT statement: a fixed address and port, or the element of a map.
func (e *nftEval) dnat(m map[string]any, c *nftConn, p *nftPacket) {
	e.t.Helper()
	var addr string
	port := c.origDport
	switch a := m["addr"].(type) {
	case string:
		addr = a
		if pv, ok := m["port"].(float64); ok {
			port = int(pv)
		}
	case map[string]any:
		mm, ok := a["map"].(map[string]any)
		if !ok {
			e.t.Fatalf("the interpreter does not know the DNAT %s", jsOf(m))
		}
		key := e.value(mm["key"], c, p)
		md := e.maps[strings.TrimPrefix(mm["data"].(string), "@")]
		found := false
		for _, el := range md.Elements {
			if e.elementMatches(key, el.Key) {
				parts := strings.Split(el.Value, " . ")
				addr = parts[0]
				if len(parts) > 1 {
					port, _ = strconv.Atoi(parts[1])
				}
				found = true
				break
			}
		}
		if !found {
			return // no element: the connection is not translated
		}
	default:
		e.t.Fatalf("the interpreter does not know the DNAT %s", jsOf(m))
	}
	c.dnat = true
	c.replySrc, c.replySport = netip.MustParseAddr(addr), port
}

// value evaluates an expression: an address, a number, a string or a list (a concatenation, a list of flags).
func (e *nftEval) value(x any, c *nftConn, p *nftPacket) any {
	e.t.Helper()
	switch v := x.(type) {
	case float64, string:
		return v
	case map[string]any:
		for k, inner := range v {
			switch k {
			case "ct":
				mm := inner.(map[string]any)
				key, _ := mm["key"].(string)
				dir, _ := mm["dir"].(string)
				switch key {
				case "ip saddr":
					if dir == "reply" {
						return c.replySrc
					}
					return c.origSrc
				case "ip daddr":
					if dir == "reply" {
						return c.replyDst
					}
					return c.origDst
				case "proto-src":
					if dir == "reply" {
						return float64(c.replySport)
					}
					return float64(c.origSport)
				case "proto-dst":
					if dir == "reply" {
						return float64(c.replyDport)
					}
					return float64(c.origDport)
				case "direction":
					return p.dir
				case "status":
					if c.dnat {
						return []any{"dnat"}
					}
					return []any{}
				case "state":
					if c.replied {
						return []any{"established"}
					}
					return []any{"new"}
				case "mark":
					return float64(c.ctmark)
				}
			case "meta":
				switch inner.(map[string]any)["key"] {
				case "mark":
					return float64(p.mark)
				case "l4proto":
					return c.proto
				case "iifname":
					return p.iif
				case "nfproto":
					return "ipv4"
				case "length":
					return float64(100)
				}
			case "payload":
				mm := inner.(map[string]any)
				proto, field := mm["protocol"].(string), mm["field"].(string)
				switch {
				case proto == "ip" && field == "saddr":
					return p.src
				case proto == "ip" && field == "daddr":
					return p.dst
				case (proto == "th" || proto == c.proto) && field == "dport":
					return float64(p.dport)
				case (proto == "th" || proto == c.proto) && field == "sport":
					return float64(p.sport)
				case proto == "tcp" || proto == "udp":
					return nil // a header the packet does not have: nothing matches it
				}
			case "fib":
				if slicesContains(e.local[p.iif], p.dst) {
					return "local"
				}
				return "unicast"
			case "numgen":
				return float64(p.rnd)
			case "concat":
				var out []any
				for _, part := range inner.([]any) {
					out = append(out, e.value(part, c, p))
				}
				return out
			case "&", "|", "<<":
				l := inner.([]any)
				la, lb := e.value(l[0], c, p), e.value(l[1], c, p)
				if la == nil || lb == nil {
					return nil // a header the packet does not have (the TCP flags of a UDP datagram): nothing matches it
				}
				a, b := e.num(la), e.num(lb)
				switch k {
				case "&":
					return float64(a & b)
				case "|":
					return float64(a | b)
				default:
					return float64(a << b)
				}
			}
		}
	}
	e.t.Fatalf("the interpreter does not know the expression %s", jsOf(x))
	return nil
}

func slicesContains(as []netip.Addr, a netip.Addr) bool {
	for _, x := range as {
		if x == a {
			return true
		}
	}
	return false
}

func (e *nftEval) num(v any) uint64 {
	e.t.Helper()
	switch n := v.(type) {
	case float64:
		return uint64(n)
	case string:
		if x, err := strconv.ParseUint(strings.TrimPrefix(n, "0x"), 16, 64); err == nil && strings.HasPrefix(n, "0x") {
			return x
		}
		if x, err := strconv.ParseUint(n, 10, 64); err == nil {
			return x
		}
	}
	e.t.Fatalf("not a number: %v", v)
	return 0
}

// match compares the left value with the right side of a match.
func (e *nftEval) match(op string, left, right any, c *nftConn, p *nftPacket) bool {
	e.t.Helper()
	l := e.value(left, c, p)
	if l == nil {
		return false
	}
	switch op {
	case "==", "in":
		return e.matches(l, right)
	case "!=":
		return !e.matches(l, right)
	case "<", ">", "<=", ">=":
		a, b := e.num(l), e.num(right)
		switch op {
		case "<":
			return a < b
		case ">":
			return a > b
		case "<=":
			return a <= b
		}
		return a >= b
	}
	e.t.Fatalf("the interpreter does not know the operator %q", op)
	return false
}

func (e *nftEval) matches(l, right any) bool {
	e.t.Helper()
	if flags, ok := l.([]any); ok && !isConcatValue(l) {
		// a list of flags (ct status, ct state): any of them
		for _, f := range flags {
			if e.matches(f, right) {
				return true
			}
		}
		return false
	}
	switch r := right.(type) {
	case string:
		if name, ok := strings.CutPrefix(r, "@"); ok {
			els, isSet := e.sets[name]
			if !isSet {
				if md, isMap := e.maps[name]; isMap {
					for _, el := range md.Elements {
						els = append(els, el.Key)
					}
				} else {
					e.t.Fatalf("no set %s", name)
				}
			}
			for _, el := range els {
				if e.elementMatches(l, el) {
					return true
				}
			}
			return false
		}
		return e.partMatches(l, r)
	case float64:
		return e.partMatches(l, strconv.FormatUint(uint64(r), 10))
	case []any:
		for _, x := range r {
			if e.matches(l, x) {
				return true
			}
		}
		return false
	case map[string]any:
		if s, ok := r["set"].([]any); ok {
			for _, x := range s {
				if e.matches(l, x) {
					return true
				}
			}
			return false
		}
		if pf, ok := r["prefix"].(map[string]any); ok {
			return e.partMatches(l, fmt.Sprintf("%v/%v", pf["addr"], pf["len"]))
		}
		if rg, ok := r["range"].([]any); ok {
			return e.partMatches(l, fmt.Sprintf("%v-%v", rg[0], rg[1]))
		}
	}
	e.t.Fatalf("the interpreter does not know the right side %s", jsOf(right))
	return false
}

// isConcatValue tells a concatenation (addresses, ports, names) from a list of flags (strings only).
func isConcatValue(v any) bool {
	l, ok := v.([]any)
	if !ok {
		return false
	}
	for _, x := range l {
		if _, isAddr := x.(netip.Addr); isAddr {
			return true
		}
		if _, isNum := x.(float64); isNum {
			return true
		}
	}
	return false
}

// elementMatches matches a value against an element of a set or map (parts joined with " . ").
func (e *nftEval) elementMatches(l any, el string) bool {
	if parts, ok := l.([]any); ok {
		els := strings.Split(el, " . ")
		if len(els) != len(parts) {
			return false
		}
		for i := range parts {
			if !e.partMatches(parts[i], els[i]) {
				return false
			}
		}
		return true
	}
	return e.partMatches(l, el)
}

// partMatches matches one value against one part of an element: an address, prefix or range of addresses, a
// port or range of ports, or a name.
func (e *nftEval) partMatches(v any, s string) bool {
	switch x := v.(type) {
	case netip.Addr:
		if p, err := netip.ParsePrefix(s); err == nil {
			return p.Contains(x)
		}
		if lo, hi, ok := strings.Cut(s, "-"); ok {
			a, e1 := netip.ParseAddr(lo)
			b, e2 := netip.ParseAddr(hi)
			return e1 == nil && e2 == nil && a.Compare(x) <= 0 && x.Compare(b) <= 0
		}
		a, err := netip.ParseAddr(s)
		return err == nil && a == x
	case float64:
		n := int(x)
		if lo, hi, ok := strings.Cut(s, "-"); ok {
			a, e1 := strconv.Atoi(lo)
			b, e2 := strconv.Atoi(hi)
			return e1 == nil && e2 == nil && a <= n && n <= b
		}
		if strings.HasPrefix(s, "0x") {
			m, err := strconv.ParseUint(s[2:], 16, 64)
			return err == nil && uint64(n) == m
		}
		m, err := strconv.Atoi(s)
		return err == nil && m == n
	case string:
		return x == s
	}
	return false
}

// routeOf is the route the policy rules of the target give a packet: the rules in the order of their
// priorities, each looking up its table (the longest prefix, then the lowest metric) and the next rule asked
// when the table has no route. ok is false when no rule of the target decides (the main table).
func routeOf(tg *Target, mark uint32, iif string, src, dst netip.Addr) (r executor.Route, ok bool) {
	rules := append([]executor.Rule(nil), tg.Rules...)
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Priority < rules[j].Priority })
	for _, rule := range rules {
		if rule.Action != "add" || rule.Family != 4 {
			continue
		}
		if rule.Iif != "" && rule.Iif != iif {
			continue
		}
		if rule.From != "" && !prefixOrAddr(rule.From).Contains(src) {
			continue
		}
		if rule.To != "" && !prefixOrAddr(rule.To).Contains(dst) {
			continue
		}
		if rule.Fwmark != "" {
			v, m, _ := strings.Cut(rule.Fwmark, "/")
			val, _ := strconv.ParseUint(strings.TrimPrefix(v, "0x"), 16, 32)
			mask := uint64(0xffffffff)
			if m != "" {
				mask, _ = strconv.ParseUint(strings.TrimPrefix(m, "0x"), 16, 32)
			}
			if uint64(mark)&mask != val {
				continue
			}
		}
		best, bits, metric := -1, -1, 0
		for i, rt := range tg.Routes {
			if rt.Table != rule.Table || rt.Action == "delete" {
				continue
			}
			p := netip.MustParsePrefix("0.0.0.0/0")
			if rt.Dst != "default" {
				p = prefixOrAddr(rt.Dst)
			}
			if !p.Contains(dst) {
				continue
			}
			m := 0
			if rt.Metric != nil {
				m = *rt.Metric
			}
			if p.Bits() > bits || (p.Bits() == bits && m < metric) {
				best, bits, metric = i, p.Bits(), m
			}
		}
		if best >= 0 {
			return tg.Routes[best], true
		}
	}
	return executor.Route{}, false
}

func prefixOrAddr(s string) netip.Prefix {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked()
	}
	a := netip.MustParseAddr(s)
	return netip.PrefixFrom(a, 32)
}

// faultByID is the fault of a mark's id.
func faultByID(tg *Target, id int) (Fault, bool) {
	for _, f := range tg.Faults {
		if f.ID == id {
			return f, true
		}
	}
	return Fault{}, false
}

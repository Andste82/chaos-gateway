package api_test

// The projection of the release data (issue #179): what a gateway compiled for its active revision, reduced to what
// a user sees in the packet path and in the services, and the simulated host it was compiled on. This one file is
// shared by both sides of the comparison. tools/releasedata/generate.sh copies it into the worktree of a release
// (as zz_releasedata_projection_test.go, behind the build tag releasedata) where the generator writes
// expected/target.json with it; releasedata_test.go projects what the current build compiles from the same data
// with it. So it imports nothing but the standard library and works on the JSON of compiler.Target, whose field
// names can change between releases without the projection having to know both.

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// rdHost is the simulated host the release data was written on: the links with their kind, MAC and addresses, the
// default routes of the main table, the service namespace and the names the harness gives the gateway's own HTTPS
// certificate. The reopen needs the same host, or it would compile the old configuration for another machine.
type rdHost struct {
	Links     []rdLink  `json:"links"`
	Defaults  []rdRoute `json:"defaults"`
	ServiceNS string    `json:"service_ns"`
	TLSNames  []string  `json:"tls_names"`
}

type rdLink struct {
	Name  string   `json:"name"`
	Kind  string   `json:"kind"`
	MAC   string   `json:"mac"`
	Addrs []string `json:"addrs,omitempty"`
}

type rdRoute struct {
	Dev     string `json:"dev"`
	Gateway string `json:"gateway"`
	Metric  int    `json:"metric"`
}

// rdHostOf projects the JSON of a compiler.Host (Links with Name, MAC, Kind and Addrs of {Prefix, Secondary};
// Defaults with Dev, Gateway and Metric), sorted by name.
func rdHostOf(hostJSON []byte, serviceNS string, tlsNames []string) (rdHost, error) {
	var h struct {
		Links []struct {
			Name, MAC, Kind string
			Addrs           []struct{ Prefix string }
		}
		Defaults []struct {
			Dev, Gateway string
			Metric       int
		}
	}
	if err := json.Unmarshal(hostJSON, &h); err != nil {
		return rdHost{}, err
	}
	out := rdHost{Links: []rdLink{}, Defaults: []rdRoute{}, ServiceNS: serviceNS, TLSNames: append([]string{}, tlsNames...)}
	for _, l := range h.Links {
		pl := rdLink{Name: l.Name, Kind: l.Kind, MAC: strings.ToLower(l.MAC)}
		for _, a := range l.Addrs {
			pl.Addrs = append(pl.Addrs, a.Prefix)
		}
		out.Links = append(out.Links, pl)
	}
	sort.Slice(out.Links, func(i, j int) bool { return out.Links[i].Name < out.Links[j].Name })
	for _, d := range h.Defaults {
		out.Defaults = append(out.Defaults, rdRoute(d))
	}
	sort.Slice(out.Defaults, func(i, j int) bool { return out.Defaults[i].Dev < out.Defaults[j].Dev })
	return out, nil
}

// rdTargetDrops are the members of compiler.Target that are not behaviour: the generation and the hash, the
// allocations the engine feeds back into the next compile (device numbers, fault ids, the tables of the MTU
// faults), the process that holds the service namespace, the rendered nftables ruleset (GET /state/linux shows
// what the kernel holds; the comparison reads that) and Kea's rendered text and subnet map (the document below has
// the same content). The problems are asserted by the reopen test on their own.
var rdTargetDrops = map[string]bool{
	"generation": true, "hash": true, "device_nums": true, "fault_ids": true, "pmtu_tables": true, "nft": true,
	"problems": true, "kea": true,
}

// rdProjectTarget projects a compiled target. targetJSON is json.Marshal of the compiler.Target, keaDocument the
// result of kea.Config.Document() of its Kea configuration (nil without DHCP) and dns the DNS service's configuration
// as GET /internal/dns/config served it, without its generation. The result is the content of expected/target.json:
//   - "kea": the DHCP document with the subnets keyed by their prefix and without the ids Kea numbers them with, and
//     each subnet's option-data keyed by the option's name, so that a subnet's options, pools and reservations are
//     compared as the server is given them;
//   - "dns": the DNS service's configuration;
//   - "target": every other member of the target, minus rdTargetDrops; the faults without their mark ids, the time faults
//     (from v1.1.0 on) without the instant they took effect (rdWithoutSince).
func rdProjectTarget(targetJSON []byte, keaDocument map[string]any, dns map[string]any) (map[string]any, error) {
	var t map[string]any
	if err := json.Unmarshal(targetJSON, &t); err != nil {
		return nil, err
	}
	target := map[string]any{}
	for k, v := range t {
		if rdTargetDrops[k] {
			continue
		}
		target[k] = v
	}
	if service, ok := target["service"].(map[string]any); ok {
		delete(service, "holder_pid")
		delete(service, "holder_netns_inode")
	}
	if faults, ok := target["faults"].([]any); ok {
		for _, f := range faults {
			if m, ok := f.(map[string]any); ok {
				delete(m, "id")
			}
		}
	}
	rdWithoutSince(target["ntp_faults"])
	out := map[string]any{"target": target, "dns": dns}
	if keaDocument != nil {
		raw, err := json.Marshal(keaDocument)
		if err != nil {
			return nil, err
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		if d4, ok := doc["Dhcp4"].(map[string]any); ok {
			if subs, ok := d4["subnet4"].([]any); ok {
				keyed := map[string]any{}
				for _, s := range subs {
					m, ok := s.(map[string]any)
					if !ok {
						continue
					}
					delete(m, "id")
					// the options by their name (Kea's option-data is a list whose order means nothing), so that an
					// option more is one difference
					if opts, ok := m["option-data"].([]any); ok {
						byName := map[string]any{}
						for _, o := range opts {
							if om, ok := o.(map[string]any); ok {
								name := fmt.Sprint(om["name"])
								if om["name"] == nil {
									name = "code " + fmt.Sprint(om["code"])
								}
								byName[name] = om
							}
						}
						m["option-data"] = byName
					}
					keyed[fmt.Sprint(m["subnet"])] = m
				}
				d4["subnet4"] = keyed
			}
		}
		out["kea"] = doc
	}
	return out, nil
}

// rdProjectNTP projects the NTP server's configuration as GET /internal/ntp/config served it (from v1.1.0 on): without its
// generation, and its faults without the instant each took effect (rdWithoutSince). It is the content of
// expected/ntp-config.json.
func rdProjectNTP(cfg map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range cfg {
		if k != "generation" {
			out[k] = v
		}
	}
	rdWithoutSince(out["faults"])
	return out
}

// rdWithoutSince drops the "since" of each time fault of a list: the updated_at of the overlay that made it, which is the
// clock of the gateway when the overlay was made. A reopen makes the overlays again at another time, so the instant is no
// difference of the data; that the served time runs from it is the NTP server's matter.
func rdWithoutSince(faults any) {
	list, _ := faults.([]any)
	for _, f := range list {
		if m, ok := f.(map[string]any); ok {
			delete(m, "since")
		}
	}
}

// rdDifference is one difference between what the release compiled and what this build compiles: the kind
// (nftables, tc, routes, wireguard or target) and, for a text, the line with "-" (only the release has it) or "+"
// (only this build has it) in front; for target.json the JSON path with the old and the new value.
type rdDifference struct {
	Kind string `json:"kind"`
	What string `json:"what"`
}

func (d rdDifference) String() string { return d.Kind + ": " + d.What }

// rdLineDiff compares two texts as multisets of lines: the order of the lines of a set or a map in nft's output is
// not behaviour, and a moved block is not a change. Each line that one side has more often than the other is a
// difference.
func rdLineDiff(kind, old, cur string) []rdDifference {
	count := map[string]int{}
	for _, l := range strings.Split(old, "\n") {
		count[l]--
	}
	for _, l := range strings.Split(cur, "\n") {
		count[l]++
	}
	var out []rdDifference
	for l, n := range count {
		for ; n < 0; n++ {
			out = append(out, rdDifference{kind, "- " + l})
		}
		for ; n > 0; n-- {
			out = append(out, rdDifference{kind, "+ " + l})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].What < out[j].What })
	return out
}

// rdChainOrderDiff compares the order of the rules in each chain of two nft texts, which rdLineDiff does not see: nft
// evaluates a chain's rules in order, so an accept that moves behind a reject (or a jump behind the rules it guards)
// changes what passes. For each chain both texts have, the rules both have (rdLineDiff reports the others) must come in
// the same order; a rule one side has more may stand anywhere. The elements of sets and maps have no order.
func rdChainOrderDiff(kind, old, cur string) []rdDifference {
	o, c := rdChains(old), rdChains(cur)
	names := make([]string, 0, len(o))
	for name := range o {
		if _, ok := c[name]; ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var out []rdDifference
	for _, name := range names {
		a, b := rdCommon(o[name], c[name]), rdCommon(c[name], o[name])
		for i := range a {
			if a[i] != b[i] {
				out = append(out, rdDifference{kind, fmt.Sprintf("chain %s: rule %d of the rules both have was %q, is %q", name, i+1, a[i], b[i])})
				break
			}
		}
	}
	return out
}

// rdChains returns the rules of each chain of an nft text (`  chain NAME {` to `  }`), in order.
func rdChains(text string) map[string][]string {
	out := map[string][]string{}
	name := ""
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "  chain ") && strings.HasSuffix(l, " {"):
			name = strings.TrimSuffix(strings.TrimPrefix(l, "  chain "), " {")
			out[name] = []string{}
		case l == "  }":
			name = ""
		case name != "":
			out[name] = append(out[name], strings.TrimSpace(l))
		}
	}
	return out
}

// rdCommon returns the lines of a that b has too (as often as b has them), in a's order.
func rdCommon(a, b []string) []string {
	left := map[string]int{}
	for _, l := range b {
		left[l]++
	}
	var out []string
	for _, l := range a {
		if left[l] > 0 {
			left[l]--
			out = append(out, l)
		}
	}
	return out
}

// rdJSONDiff compares two decoded JSON values and reports every leaf that differs as "path: old → new", a value
// one side does not have as "<absent>".
func rdJSONDiff(kind, path string, old, cur any) []rdDifference {
	if reflect.DeepEqual(old, cur) {
		return nil
	}
	om, ook := old.(map[string]any)
	cm, cok := cur.(map[string]any)
	if ook && cok {
		keys := map[string]bool{}
		for k := range om {
			keys[k] = true
		}
		for k := range cm {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		var out []rdDifference
		for _, k := range sorted {
			ov, ohas := om[k]
			cv, chas := cm[k]
			switch {
			case !ohas:
				out = append(out, rdDifference{kind, path + "." + k + ": <absent> → " + rdShow(cv)})
			case !chas:
				out = append(out, rdDifference{kind, path + "." + k + ": " + rdShow(ov) + " → <absent>"})
			default:
				out = append(out, rdJSONDiff(kind, path+"."+k, ov, cv)...)
			}
		}
		return out
	}
	oa, ook := old.([]any)
	ca, cok := cur.([]any)
	if ook && cok {
		var out []rdDifference
		for i := 0; i < len(oa) || i < len(ca); i++ {
			p := fmt.Sprintf("%s[%d]", path, i)
			switch {
			case i >= len(oa):
				out = append(out, rdDifference{kind, p + ": <absent> → " + rdShow(ca[i])})
			case i >= len(ca):
				out = append(out, rdDifference{kind, p + ": " + rdShow(oa[i]) + " → <absent>"})
			default:
				out = append(out, rdJSONDiff(kind, p, oa[i], ca[i])...)
			}
		}
		return out
	}
	return []rdDifference{{kind, path + ": " + rdShow(old) + " → " + rdShow(cur)}}
}

func rdShow(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// rdMatches reports whether an entry of a list of expected differences (an exact text, or a regexp between slashes
// when an id or a counter is inside) matches a difference.
func rdMatches(pattern string, d rdDifference) bool {
	if len(pattern) > 1 && strings.HasPrefix(pattern, "/") && strings.HasSuffix(pattern, "/") {
		return regexp.MustCompile(pattern[1 : len(pattern)-1]).MatchString(d.String())
	}
	return pattern == d.String()
}

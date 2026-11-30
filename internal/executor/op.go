package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

// Operation types: the closed set the executor accepts.
const (
	TypeNftApply          = "nft_apply"
	TypeNftDup            = "nft_dup"
	TypeNftAddElements    = "nft_add_elements"
	TypeNftDelElements    = "nft_del_elements"
	TypeNftAddMapElements = "nft_add_map_elements"
	TypeNftDelMapElements = "nft_del_map_elements"
	TypeNftDNSElements    = "nft_dns_elements"
	TypeRouting           = "routing"
	TypeTC                = "tc"
	TypeOffloads          = "offloads"
	TypeDockerUser        = "docker_user"
	TypeAssign            = "assign_interfaces"
	TypeLinks             = "links"
	TypeSysctl            = "sysctl"
	TypeWireGuard         = "wireguard"
	TypeBird              = "bird"
	TypeConntrackDelete   = "conntrack_delete"
	TypeNeighProbe        = "neigh_probe"
	TypeServiceNS         = "service_ns"
	TypeProbeNS           = "probe_ns"
	TypeProbeRun          = "probe_run"
	TypeRead              = "read"
)

// Operation is one typed request. Exactly one of the implementations below.
type Operation interface {
	// OpType is the wire name.
	OpType() string
	// Namespace is the target network namespace; empty means the executor's own.
	Namespace() string
	// Mutates reports whether the operation changes kernel state (it bumps the generation).
	Mutates() bool
	// Validate checks the operation by itself, independent of any scope.
	validate() error
}

// Target carries the optional network namespace every operation takes.
type Target struct {
	NS string `json:"namespace,omitempty"`
}

// Namespace returns the target namespace.
func (t Target) Namespace() string { return t.NS }

var nsName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func (t Target) validate() error {
	if t.NS != "" && !nsName.MatchString(t.NS) {
		return fmt.Errorf("invalid namespace name %q", t.NS)
	}
	return nil
}

// NftApply replaces objects of table `inet chaosgw` atomically (`nft -j -f`). Ruleset is an
// nftables JSON document ({"nftables":[...]}).
type NftApply struct {
	Target
	Ruleset json.RawMessage `json:"ruleset"`
}

// NftAddElements adds elements to an existing set of the table: the narrow incremental update
// used for DNS-derived address sets and identity changes (plan §3.4).
type NftAddElements struct {
	Target
	Set      string   `json:"set"`
	Elements []string `json:"elements"`
	// TimeoutSeconds is the lifetime of the elements; 0 means the set's default.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// NftMapElement is one element of a named map of the table: Key is the element's key, one nft
// literal token per field joined with " . " (nft's own concatenation syntax, chosen because it
// stays unambiguous next to the dots inside an address), for instance "10.10.0.31" (the identity
// map) or "10.10.0.31 . 203.0.113.10 . 6 . 443" (device, destination, protocol and port: the most
// specific level of the classification lookup chain, plan §3.3). Value is the data: a decimal
// integer for a map whose value type is "mark" (the identity map's device numeral), or the name of
// a chain the element jumps to for a map whose value type is "verdict" (a classification map; the
// chain must already exist in the kernel, e.g. one the compiler created for a resolved fault id).
type NftMapElement struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// NftAddMapElements adds or replaces elements of an existing map of the table: the map counterpart
// of NftAddElements, used for the identity map (an address's device changes) and the
// classification maps (a device's winning fault id changes) without a full nft reload (plan §3.3,
// §3.4): an identity or classification change is one element update, not a structural apply.
type NftAddMapElements struct {
	Target
	Map      string          `json:"map"`
	Elements []NftMapElement `json:"elements"`
}

// NftDelMapElements deletes elements from a map of the table by key; the data is not needed to
// delete. nft refuses to delete an element that is not in the map, and the whole request fails
// then (like NftDelElements).
type NftDelMapElements struct {
	Target
	Map  string   `json:"map"`
	Keys []string `json:"keys"`
}

// DNSElement is one address a client resolved for a name: an element of a DNS-derived set (plan §2.6),
// whose key is the client's address and the address in the answer.
type DNSElement struct {
	Client string `json:"client"`
	Addr   string `json:"addr"`
	// TimeoutSeconds is the lifetime the element is written with (plan §2.6: max(DNS TTL, 10 min)).
	TimeoutSeconds int `json:"timeout_seconds"`
	// Replace refreshes an element that exists: the kernel does not change the lifetime of an element that
	// is there already, so it is deleted and added again in the same transaction. An element that is not
	// there (it ran out meanwhile) is added.
	Replace bool `json:"replace,omitempty"`
	// Delete takes the element out of the set instead of writing it (TimeoutSeconds and Replace are
	// not set): the engine re-keys an element when its client's address went to another device (plan
	// §2.3). An element that is not there (it ran out meanwhile) is no error.
	Delete bool `json:"delete,omitempty"`
}

// DNSSetUpdate are the elements to write into one DNS-derived set.
type DNSSetUpdate struct {
	Set      string       `json:"set"`
	Elements []DNSElement `json:"elements"`
}

// NftDNSElements writes the elements of DNS-derived address sets (plan §2.6, §3.4, §3.11): what the DNS
// proxy answered a client, entered before the answer goes out. It is the one operation that does not wait for
// a plan: it runs on a netlink connection of its own that the executor keeps open (a process per answer
// limited the proxy of spike S5 to ~280 queries/s), beside whatever the writer is doing, one request at
// a time. The kernel serializes the transactions, and an apply never flushes these sets (S11). It takes
// the sets of this one kind only (DNSSetName), so it cannot change any other set.
type NftDNSElements struct {
	Target
	Updates []DNSSetUpdate `json:"updates"`
}

// Route is a route in one of Chaos Gateway's tables. The executor tags it with its own protocol.
type Route struct {
	Action string `json:"action"` // replace | delete
	Family int    `json:"family"` // 4 | 6
	Table  int    `json:"table"`
	Dst    string `json:"dst"`            // CIDR, address or "default"
	Via    string `json:"via,omitempty"`  // gateway address
	Dev    string `json:"dev,omitempty"`  // assigned interface
	Type   string `json:"type,omitempty"` // unicast (default) | blackhole | unreachable | prohibit
	Metric *int   `json:"metric,omitempty"`
	// MTU, when set, is the path MTU the route carries and locks (`mtu lock N`): the kernel
	// answers a packet that does not fit with "fragmentation needed" and never learns another value
	// (the PMTU mirror tables, plan §2.5).
	MTU int `json:"mtu,omitempty"`
}

// Rule is a policy-routing rule that sends matching traffic to one of Chaos Gateway's tables.
// The executor tags it with its own protocol, so it can never delete or change foreign rules.
type Rule struct {
	Action   string `json:"action"` // add | delete
	Family   int    `json:"family"` // 4 | 6
	Priority int    `json:"priority"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Fwmark   string `json:"fwmark,omitempty"` // value or value/mask, hex or decimal
	Iif      string `json:"iif,omitempty"`
	Oif      string `json:"oif,omitempty"`
	Table    int    `json:"table"`
}

// NftDelElements deletes elements from a set of the table: the other half of an identity change,
// when a device loses an address. nft refuses to delete an element that is not in the set, and the
// whole request fails then.
type NftDelElements struct {
	Target
	Set      string   `json:"set"`
	Elements []string `json:"elements"`
}

// The interfaces of the pair are fixed: the operation cannot touch any other interface.
const (
	ServiceHostIf = "svc0"
	ServicePeerIf = "svc1"
)

// The redirect inside the service namespace (plan §3.3, "Redirect inside"): what arrives on the namespace's end of
// the pair for another address than its own is redirected to the TLS responder, which listens on
// ServiceTLSPort and reads the original destination with SO_ORIGINAL_DST. The chain is part of the namespace: the
// executor writes it when it makes the namespace (ServiceNS ensure), and the apply reads it back to find a
// namespace that lacks it.
const (
	ServiceTLSPort       = 9443
	ServiceRedirectChain = "svc_redirect"
)

// ServiceNS sets up the service namespace (plan §3.3, D29): the named namespace the gateway
// services (DNS proxy, TLS responder) run in, and the veth pair that connects it to the gateway.
// `ensure` creates the namespace when it is missing (or attaches the namespace of the holder
// container with HolderPID), creates the pair, gives both ends their addresses, brings them up and
// points the namespace's default route at the gateway end. Everything is fixed: the operation
// takes names and link-local addresses, never a command.
type ServiceNS struct {
	Target
	Action string `json:"action"` // ensure | delete
	// Name is the service namespace.
	Name string `json:"name"`
	// HostIf stays in the gateway's namespace, PeerIf goes into the service namespace.
	HostIf string `json:"host_if"`
	PeerIf string `json:"peer_if"`
	// HostCIDR and PeerCIDR are the two ends' addresses, link-local and in one subnet.
	HostCIDR string `json:"host_cidr"`
	PeerCIDR string `json:"peer_cidr"`
	// HolderPID is the process whose network namespace becomes the service namespace; 0 creates an
	// empty one.
	HolderPID int `json:"holder_pid,omitempty"`
	// HolderNetnsInode is the inode of HolderPID's network namespace as the holder itself observed it
	// when it wrote its PID file (M6b-10); 0 skips the check. A PID whose current namespace inode does
	// not match was reused by another process since the holder last reported it.
	HolderNetnsInode uint64 `json:"holder_netns_inode,omitempty"`
	// recreate is set by the executor when the namespace belongs to a holder that is gone: it is
	// deleted first, together with the pair that leads into it.
	recreate bool
}

// ServiceNSState is what a service_ns read returns.
type ServiceNSState struct {
	Exists bool `json:"exists"`
	// HolderMatches is true when no holder was asked for, or the namespace is the holder's.
	HolderMatches bool `json:"holder_matches"`
	// HolderExists is true when no holder was asked for, or its own network namespace could be
	// read: false means the PID is gone (M6b-02), not merely unattached yet.
	HolderExists bool `json:"holder_exists"`
}

// Routing changes routes and rules.
type Routing struct {
	Target
	Routes []Route `json:"routes,omitempty"`
	Rules  []Rule  `json:"rules,omitempty"`
}

// TCEntry is one tc command. Args are validated tokens; the interface is a field of its own.
type TCEntry struct {
	Object string `json:"object"` // qdisc | class | filter
	Action string `json:"action"` // add | replace | change | delete
	Dev    string `json:"dev"`
	Parent string `json:"parent,omitempty"` // root | ingress | clsact | handle
	Handle string `json:"handle,omitempty"`
	// ClassID names a class (major:minor); classes have no handle. It precedes the kind in the command.
	ClassID string   `json:"classid,omitempty"`
	Args    []string `json:"args,omitempty"` // kind and parameters, e.g. ["netem","delay","50ms"]
}

// TC changes the qdisc tree of assigned interfaces (`tc -batch`).
type TC struct {
	Target
	Entries []TCEntry `json:"entries"`
}

// Offloads switches GRO, GSO, TSO and LRO off on interfaces (`ethtool -K`) and verifies it.
type Offloads struct {
	Target
	Devs []string `json:"devs"`
}

// DockerUser maintains the accept rules for Chaos Gateway's interfaces in Docker's DOCKER-USER
// chain, the only place outside the own table the executor may write (plan §3.4, spike S7).
type DockerUser struct {
	Target
	Action string   `json:"action"` // ensure | remove
	Devs   []string `json:"devs"`
	// OptionalChain skips the operation without error when the chain does not exist (a host
	// without Docker).
	OptionalChain bool `json:"optional_chain,omitempty"`
}

// AssignInterfaces replaces the set of interfaces that belong to Chaos Gateway (test networks,
// uplink, helper devices). tc, routing and DOCKER-USER operations are limited to this set.
type AssignInterfaces struct {
	Target
	Devs []string `json:"devs"`
	// OSOwned is the subset of Devs that is the host's own (the uplink, the management interface):
	// assigned for tc, routing and DOCKER-USER like any other, but links, sysctl, wireguard and
	// service_ns refuse to touch it (M3-01).
	OSOwned []string `json:"os_owned,omitempty"`
}

// LinkEntry is one change of the links Chaos Gateway owns: its bridges, their ports and addresses.
type LinkEntry struct {
	// Action: add_bridge (if missing) | delete_bridge | add_ifb (if missing) | delete_ifb | enslave (Name
	// becomes a port of Master) | release (Name leaves its bridge) | up | down | addr_replace |
	// addr_delete (CIDR on Name). The IFB actions take the name IFBName only.
	Action string `json:"action"`
	Name   string `json:"name"`
	Master string `json:"master,omitempty"`
	CIDR   string `json:"cidr,omitempty"`
}

// IFBName is the one IFB device Chaos Gateway creates: the tunnel faults of M10 redirect the encrypted
// UDP that comes from a WireGuard peer into it and impair it there (plan §2.2.1, spike S15). The
// executor creates and deletes no other IFB, and a tc filter may redirect to no other device.
const IFBName = "ifb-cgw"

// deleteKinds names the kind of device each deleting link action is allowed to delete.
var deleteKinds = map[string]string{"delete_bridge": "bridge", "delete_ifb": "ifb"}

// Links creates and deletes bridges, attaches ports, sets link state and addresses. Every
// interface it names must be assigned.
type Links struct {
	Target
	Entries []LinkEntry `json:"entries"`
}

// SysctlEntry sets one kernel parameter of a closed list.
type SysctlEntry struct {
	Name  string `json:"name"` // ip_forward | accept_ra | disable_ipv6
	Dev   string `json:"dev,omitempty"`
	Value int    `json:"value"`
}

// Sysctl sets IPv4 forwarding and the IPv6 switches of assigned interfaces.
type Sysctl struct {
	Target
	Entries []SysctlEntry `json:"entries"`
}

// WGPeer is a peer of a WireGuard interface. Keys are given as public keys and references: the
// preshared key of a peer is looked up in the key provider under PresharedKeyRef, so no secret
// passes through an operation.
type WGPeer struct {
	PublicKey       string   `json:"public_key"`
	PresharedKeyRef string   `json:"preshared_key_ref,omitempty"`
	AllowedIPs      []string `json:"allowed_ips"`
	Keepalive       int      `json:"keepalive,omitempty"` // seconds, 0 off
	Endpoint        string   `json:"endpoint,omitempty"`  // host:port; set when the gateway initiates
}

// WireGuard creates, updates or deletes a WireGuard interface (plan §2.2.1). `ensure` creates the
// device when it is missing, sets its MTU and synchronizes key, port and peers with `wg syncconf`:
// unchanged peers keep their session, so a re-apply does not interrupt a tunnel. Address and link
// state are set with the links operation. The private key is looked up under KeyRef.
type WireGuard struct {
	Target
	Action     string   `json:"action"` // ensure | delete
	Name       string   `json:"name"`
	ListenPort int      `json:"listen_port,omitempty"`
	MTU        int      `json:"mtu,omitempty"`
	KeyRef     string   `json:"key_ref,omitempty"`
	Peers      []WGPeer `json:"peers,omitempty"`
}

// Bird checks or applies the configuration of Chaos Gateway's BIRD instance (plan §2.2.2). `check`
// parses the text with `bird -p` and changes nothing: the preview shows BIRD's own error message.
// `apply` writes <bird dir>/<instance>.conf, parses it and has the running instance read it with
// `birdc configure`, which keeps established sessions. The text is checked before: no `include`, and
// `kernel table` only for Chaos Gateway's tables and the ones listed in ImportTables.
type Bird struct {
	Target
	Action   string `json:"action"` // check | apply
	Instance string `json:"instance"`
	Config   string `json:"config"`
	// ImportTables are the kernel tables the configuration may read besides Chaos Gateway's own.
	ImportTables []int `json:"import_tables,omitempty"`
}

// ConntrackFlow names one tracked connection by its original tuple: the direction in which the
// first packet went (plan §2.2). Only IPv4 and the protocols with a tuple the closed operation
// understands are accepted.
type ConntrackFlow struct {
	Proto string `json:"proto"` // tcp | udp | icmp
	Src   string `json:"src"`
	Dst   string `json:"dst"`
	// SPort and DPort are the original ports of tcp and udp.
	SPort int `json:"sport,omitempty"`
	DPort int `json:"dport,omitempty"`
	// ICMPType, ICMPCode and ICMPID identify an icmp flow (the echo id tells concurrent pings apart).
	ICMPType *int `json:"icmp_type,omitempty"`
	ICMPCode *int `json:"icmp_code,omitempty"`
	ICMPID   *int `json:"icmp_id,omitempty"`
}

// ConntrackDelete deletes the named connections from the connection tracking table (`conntrack -D`),
// one command per flow. A flow that is gone already (it timed out, or the cut closed it) is not an
// error: the operation is idempotent. It is how "also cut existing connections" (plan §2.4) removes
// what a window of TCP resets cannot reach (UDP, ICMP, idle TCP), and the operation takes tuples, never
// a filter, so it cannot delete more than it names.
type ConntrackDelete struct {
	Target
	Flows []ConntrackFlow `json:"flows"`
}

// MaxConntrackFlows is the most flows one conntrack_delete takes; a caller with more splits them.
const MaxConntrackFlows = 4096

// NeighProbe asks the kernel to check that the named neighbors are still there (plan §2.3, issue #164): each entry of
// the neighbor table is put into the state PROBE (`ip neigh change ADDR dev DEV nud probe`), and the kernel sends up to
// ucast_probes unicast ARP requests to the MAC address the entry has, one each retrans_time. An answer makes the entry
// REACHABLE, none makes it FAILED; the state engine reads which it was with the next neighbor read. The entry keeps its
// MAC address, and an entry that is not there (any more) is left alone: the operation can only make the kernel ask an
// address it already knows on an interface of Chaos Gateway, never create an entry or change where one points.
type NeighProbe struct {
	Target
	Entries []NeighProbeEntry `json:"entries"`
}

// NeighProbeEntry is one neighbor: an IPv4 address on an interface.
type NeighProbeEntry struct {
	Dev     string `json:"dev"`
	Address string `json:"address"`
}

// MaxNeighProbes is the most entries one neigh_probe takes; a caller with more splits them.
const MaxNeighProbes = 1024

// NeighProbeResult is the data of a neigh_probe: the entries the kernel did not put into PROBE, by their index in
// Entries. Such an entry was gone (removed by the garbage collector) or not valid (FAILED or INCOMPLETE: the kernel has no
// MAC address to ask) when the request ran, so no ARP request was sent for it.
type NeighProbeResult struct {
	Missed []int `json:"missed,omitempty"`
}

// Read queries kernel state through the standard tools.
type Read struct {
	Target
	What  string `json:"what"` // links | addrs | routes | rules | nft | qdiscs | classes | filters | tc | offloads
	Dev   string `json:"dev,omitempty"`
	Table string `json:"table,omitempty"` // routes: table name or number, empty means all
	// Dst and Src are the IPv4 addresses of a route_get read: the destination to look up and the
	// source address of the packet; Dev is then the interface the packet arrives on (`iif`).
	Dst string `json:"dst,omitempty"`
	Src string `json:"src,omitempty"`
	// Name selects the parameter of a sysctl read (ip_forward | accept_ra | disable_ipv6).
	Name string `json:"name,omitempty"`
	// Instance names the BIRD instance of a bird read.
	Instance string `json:"instance,omitempty"`
	// Service names the service namespace of a service_ns read, PID the holder it should belong to
	// (0: any).
	Service string `json:"service,omitempty"`
	PID     int    `json:"pid,omitempty"`
}

// Read targets.
const (
	ReadLinks  = "links"
	ReadAddrs  = "addrs"
	ReadRoutes = "routes"
	// ReadRouteGet asks the kernel which route a packet takes (`ip -j route get Dst from Src iif
	// Dev`, RouteGetResult): the policy rules and the tables they select, as the forwarding path
	// evaluates them. It changes nothing.
	ReadRouteGet = "route_get"
	ReadRules    = "rules"
	ReadNft      = "nft"
	// ReadNftDup returns the table of the duplication hook (nftdup.go) as `nft -j list` prints it; a
	// missing table is an empty ruleset.
	ReadNftDup  = "nft_dup"
	ReadQdiscs  = "qdiscs"
	ReadClasses = "classes"
	ReadFilters = "filters"
	// ReadTC returns the whole tc state of one interface, with counters, in the normalized form of
	// linux.NormTree (`tc -s -j` qdisc, class and filter listings, normalized). Dev is required.
	ReadTC       = "tc"
	ReadOffloads = "offloads"
	// ReadSysctl returns the value of one parameter (Name, Dev) as a number.
	ReadSysctl = "sysctl"
	// ReadAssigned returns the interfaces assigned to Chaos Gateway; ReadDockerUser the accept
	// rules of Chaos Gateway in DOCKER-USER (linux.DockerUserState).
	// ReadNeighbors returns the IPv4 neighbor table (ARP), optionally of one interface.
	ReadNeighbors = "neighbors"
	// ReadConntrack returns the tracked IPv4 connections.
	ReadConntrack = "conntrack"
	// ReadBird returns the state of the BIRD instance Instance (BirdState): whether it runs, the hash
	// of its configuration file and its protocols.
	ReadBird = "bird"
	// ReadWireGuard returns a WireGuard interface and its peers (linux.WGInfo), without any secret.
	ReadWireGuard = "wireguard"
	// ReadServiceNS reports whether the named service namespace exists and, when a holder PID is
	// given, whether it is the network namespace of that process (ServiceNSState).
	ReadServiceNS  = "service_ns"
	ReadAssigned   = "assigned"
	ReadDockerUser = "docker_user"
	// ReadHostNet returns where the host's operating system configures network interfaces (netplan,
	// NetworkManager; HostNetState): the preflight's check that test interfaces carry no OS configuration.
	ReadHostNet = "host_net"
	// ReadHostPreflight returns the checks the executor makes of the host it runs on (HostPreflightState): the tools, the
	// kernel modules it loads, forwarding, /proc/sys, the namespaces, other firewalls and the data directories (M28).
	ReadHostPreflight = "host_preflight"
)

func (NftApply) OpType() string          { return TypeNftApply }
func (NftAddElements) OpType() string    { return TypeNftAddElements }
func (NftDelElements) OpType() string    { return TypeNftDelElements }
func (NftAddMapElements) OpType() string { return TypeNftAddMapElements }
func (NftDelMapElements) OpType() string { return TypeNftDelMapElements }
func (NftDNSElements) OpType() string    { return TypeNftDNSElements }
func (Routing) OpType() string           { return TypeRouting }
func (TC) OpType() string                { return TypeTC }
func (Offloads) OpType() string          { return TypeOffloads }
func (DockerUser) OpType() string        { return TypeDockerUser }
func (AssignInterfaces) OpType() string  { return TypeAssign }
func (Links) OpType() string             { return TypeLinks }
func (Sysctl) OpType() string            { return TypeSysctl }
func (WireGuard) OpType() string         { return TypeWireGuard }
func (Bird) OpType() string              { return TypeBird }
func (ConntrackDelete) OpType() string   { return TypeConntrackDelete }
func (NeighProbe) OpType() string        { return TypeNeighProbe }
func (ServiceNS) OpType() string         { return TypeServiceNS }
func (Read) OpType() string              { return TypeRead }

func (NftApply) Mutates() bool          { return true }
func (NftAddElements) Mutates() bool    { return true }
func (NftDelElements) Mutates() bool    { return true }
func (NftAddMapElements) Mutates() bool { return true }
func (NftDelMapElements) Mutates() bool { return true }
func (NftDNSElements) Mutates() bool    { return true }
func (Routing) Mutates() bool           { return true }
func (TC) Mutates() bool                { return true }
func (Offloads) Mutates() bool          { return true }
func (DockerUser) Mutates() bool        { return true }
func (AssignInterfaces) Mutates() bool  { return true }
func (Links) Mutates() bool             { return true }
func (Sysctl) Mutates() bool            { return true }
func (WireGuard) Mutates() bool         { return true }
func (ServiceNS) Mutates() bool         { return true }
func (ConntrackDelete) Mutates() bool   { return true }
func (o Bird) Mutates() bool            { return o.Action == "apply" }
func (Read) Mutates() bool              { return false }

// NeighProbe changes no state the executor applies: the neighbor table is what the kernel learns, not configuration, so
// a probe makes no new generation.
func (NeighProbe) Mutates() bool { return false }

// Envelope is the wire form of an operation: the type and the operation's own fields side by side.
type envelope struct {
	Type string `json:"type"`
}

// ErrDecode is wrapped by every decoder error.
var ErrDecode = errors.New("invalid operation")

const maxOperationBytes = 8 << 20

// Decode parses and validates one operation. It is strict: unknown types, unknown fields, trailing
// data, duplicate keys and malformed values are errors. It never panics on any input.
func Decode(data []byte) (Operation, error) {
	if len(data) > maxOperationBytes {
		return nil, fmt.Errorf("%w: %d bytes exceed the limit of %d", ErrDecode, len(data), maxOperationBytes)
	}
	if err := checkNoDuplicateKeys(data); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecode, err)
	}
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecode, err)
	}
	var op Operation
	switch env.Type {
	case TypeNftApply:
		op = &NftApply{}
	case TypeNftDup:
		op = &NftDup{}
	case TypeNftAddElements:
		op = &NftAddElements{}
	case TypeNftDelElements:
		op = &NftDelElements{}
	case TypeNftAddMapElements:
		op = &NftAddMapElements{}
	case TypeNftDelMapElements:
		op = &NftDelMapElements{}
	case TypeNftDNSElements:
		op = &NftDNSElements{}
	case TypeRouting:
		op = &Routing{}
	case TypeTC:
		op = &TC{}
	case TypeOffloads:
		op = &Offloads{}
	case TypeDockerUser:
		op = &DockerUser{}
	case TypeAssign:
		op = &AssignInterfaces{}
	case TypeLinks:
		op = &Links{}
	case TypeSysctl:
		op = &Sysctl{}
	case TypeWireGuard:
		op = &WireGuard{}
	case TypeBird:
		op = &Bird{}
	case TypeConntrackDelete:
		op = &ConntrackDelete{}
	case TypeNeighProbe:
		op = &NeighProbe{}
	case TypeServiceNS:
		op = &ServiceNS{}
	case TypeProbeNS:
		op = &ProbeNS{}
	case TypeProbeRun:
		op = &ProbeRun{}
	case TypeRead:
		op = &Read{}
	default:
		return nil, fmt.Errorf("%w: unknown operation type %q", ErrDecode, env.Type)
	}
	// the type field is part of the envelope, not of the operation: strip it, then decode strictly
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecode, err)
	}
	delete(fields, "type")
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecode, err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(op); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrDecode, env.Type, err)
	}
	if err := op.validate(); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrDecode, env.Type, err)
	}
	return op, nil
}

// Encode returns the wire form of an operation.
func Encode(op Operation) ([]byte, error) {
	body, err := json.Marshal(op)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	t, _ := json.Marshal(op.OpType())
	fields["type"] = t
	return json.Marshal(fields)
}

// checkNoDuplicateKeys rejects objects with a repeated key at any depth: the two decoders of a
// pipeline could otherwise disagree about which value counts.
func checkNoDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := walkJSON(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err == nil {
		return errors.New("trailing data after the operation")
	}
	return nil
}

func walkJSON(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			k, _ := kt.(string)
			if seen[k] {
				return fmt.Errorf("duplicate key %q", k)
			}
			seen[k] = true
			if err := walkJSON(dec); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := walkJSON(dec); err != nil {
				return err
			}
		}
	}
	_, err = dec.Token() // closing delimiter
	return err
}

package api_test

// Upgrades keep the data of earlier releases (issue #179, docs/development.md "Upgrades and schema versions"). Every
// directory of testdata/releases/ holds the data directory a release's own code wrote through its HTTP API
// (tools/releasedata/generate.sh, with the generator of that release in tools/releasedata/<tag>/), what that release
// served from it, and a manifest of what only the generator knew. These tests open each of them with this build, as
// an update does, and check that the gateway comes up with everything the release left: the configuration and its
// history, the compiled behaviour, the tokens, the password, the keys, the CAs, the runs and the audit log.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Andste82/chaos-gateway/internal/apply/kernelsim"
	"github.com/Andste82/chaos-gateway/internal/auth"
	"github.com/Andste82/chaos-gateway/internal/clock"
	"github.com/Andste82/chaos-gateway/internal/compiler"
	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/kea"
	"github.com/Andste82/chaos-gateway/internal/store"
)

const releasesDir = "testdata/releases"

// releaseManifest is manifest.json of a release's data: what the generator recorded (partial-manifest.json) and
// what tools/releasedata added (the commit, the schema versions, the hashes of the files).
type releaseManifest struct {
	Release                    string    `json:"release"`
	Commit                     string    `json:"commit"`
	GeneratedAt                time.Time `json:"generated_at"`
	StoreSchemaVersion         int       `json:"store_schema_version"`
	ConfigurationSchemaVersion int       `json:"configuration_schema_version"`
	APIClock                   struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"api_clock"`
	Host                  rdHost `json:"host"`
	AdminPassword         string `json:"admin_password"`
	PreviousAdminPassword string `json:"previous_admin_password"`
	Tokens                []struct {
		Name      string `json:"name"`
		ID        string `json:"id"`
		Scope     string `json:"scope"`
		Value     string `json:"value"`
		ExpiresAt string `json:"expires_at"`
		Revoked   bool   `json:"revoked"`
	} `json:"tokens"`
	ServiceTokenFile string `json:"service_token_file"`
	Revisions        struct {
		Active        int64   `json:"active"`
		LastKnownGood int64   `json:"last_known_good"`
		NextID        int64   `json:"next_id"`
		Discarded     []int64 `json:"discarded"`
		History       []struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"history"`
	} `json:"revisions"`
	Runs []struct {
		ID       string `json:"id"`
		Scenario string `json:"scenario"`
		Status   string `json:"status"`
	} `json:"runs"`
	Captures    []string `json:"captures"`
	Idempotency struct {
		Key        string `json:"key"`
		Path       string `json:"path"`
		BodyFile   string `json:"body_file"`
		BodySHA256 string `json:"body_sha256"`
		IfMatch    string `json:"if_match"`
		Revision   int64  `json:"revision"`
		Token      string `json:"token"`
	} `json:"idempotency"`
	AuditLastID            string            `json:"audit_last_id"`
	Generation             string            `json:"generation"`
	TestCASHA256           string            `json:"test_ca_sha256"`
	UnknownCASHA256        string            `json:"unknown_ca_sha256"`
	HTTPSCertificateSHA256 string            `json:"https_certificate_sha256"`
	WireGuard              map[string]string `json:"wireguard"`
	WireGuardExports       []struct {
		Path   string `json:"path"`
		Status int    `json:"status"`
		File   string `json:"file"`
	} `json:"wireguard_exports"`
	ExportOnceExported []string            `json:"export_once_exported"`
	Networks           map[string]string   `json:"networks"`
	Problems           []string            `json:"problems"`
	ObjectIDs          map[string][]string `json:"object_ids"`
	// Overlays are the overlays the generator made for a while, with the devices' leases meanwhile (OverlayLeases):
	// what the release compiled with them is in expected/overlays/ (checkOverlaysCompile)
	Overlays []struct {
		Name string          `json:"name"`
		Body json.RawMessage `json:"body"`
		ID   string          `json:"id"`
	} `json:"overlays"`
	OverlayLeases []struct {
		Network  string `json:"network"`
		IP       string `json:"ip"`
		MAC      string `json:"mac"`
		Hostname string `json:"hostname"`
	} `json:"overlay_leases"`
	// AuditExport is the export of the audit log the generator made (from v1.2.0 on): GET Path, whose body is
	// expected/<File>; Path names an end (until) before which only the generator wrote
	AuditExport struct {
		Path string `json:"path"`
		File string `json:"file"`
	} `json:"audit_export"`
	Files map[string]string `json:"files"`
}

// releaseSet is the data of one release.
type releaseSet struct {
	name string // the tag
	dir  string
	m    releaseManifest
}

// expectedDifference is a difference this build is known to have from what a release did with the same data: a
// changed default, a new service, a changed representation. Pattern is the difference as rdDifference.String()
// prints it, or a regexp between slashes; Count is how many differences it matches (one per network, per set, ...
// the change touches), so that a regression that looks like an accepted change (an NTP redirect on one more
// interface, a second set) is one too many and fails; Reason says why it is right, Issue where it was decided. Every
// difference has to match an entry, and every entry exactly Count differences: a new one is a bug or a change users
// see on an upgrade, which gets an entry here and a line in the release notes. Notes says where users read about it:
// "<release>: <regexp>", the release that brings the change and a regexp that the section "## Upgrading from <the
// release of the data>" of its notes (docs/release-notes/<release>.md) matches
// (TestEveryAcceptedDifferenceOfAnUpgradeIsInTheReleaseNotes).
type expectedDifference struct {
	Pattern string
	Count   int
	Reason  string
	Issue   string
	Notes   string
}

// upgradeDifferences are the differences of the compiled output (GET /state/linux and the projection of the target,
// releasedata_projection_test.go) of each release's active revision.
var upgradeDifferences = map[string][]expectedDifference{
	"v1.0.0": {
		// the time service (M34): ntp.enabled is on by default, so every network of an old configuration gets the
		// gateway's NTP server in the service namespace, as it got the DNS proxy: the five networks of the lab (two
		// LANs, three WireGuard networks), never the uplink or the management interface
		{`/^nftables: \+     iifname "(br-bench|br-iot|wg-admin|wg-lab-hub|wg-site-b)" ip saddr (\S+|\{ [^}]+ \}) ip daddr [0-9.]+ udp dport 123 dnat to 169\.254\.100\.2:123$/`, 5,
			"the NTP queries to a network's gateway address go to the NTP server in the service namespace (ntp.enabled defaults to true)", "M34", `v1.1.0: NTP\s+\(UDP\s+123\)`},
		{`/^nftables: \+     iifname "(br-bench|br-iot|wg-admin|wg-lab-hub|wg-site-b)" ip saddr (\S+|\{ [^}]+ \}) ip daddr [0-9.]+ tcp dport 4460 dnat to 169\.254\.100\.2:4460$/`, 5,
			"NTS key establishment (TCP 4460) to the gateway address goes to the NTP server too, which refuses NTS (nts_seen)", "M34", `v1.1.0: NTS\s+key\s+establishment\s+\(TCP\s+4460\)`},
		{`/^nftables: \+     iifname @ifs_cg_[0-9a-f]+ oifname "svc0" ip saddr \{ [^}]+ \} ip daddr 169\.254\.100\.2 (udp dport 123|tcp dport 4460) accept$/`, 2,
			"the forward chain lets the redirected NTP and NTS traffic of the test networks into the service namespace", "M34", `v1.1.0: Every\s+test\s+network\s+gets\s+the\s+gateway's\s+NTP\s+server`},
		{`/^target: \.target\.bridges\[[0-9]+\]\.ntp: <absent> → true$/`, 2, "a LAN's bridge carries the time service", "M34", `v1.1.0: Every\s+test\s+network\s+gets\s+the\s+gateway's\s+NTP\s+server`},
		{"target: .kea.Dhcp4.subnet4.10.10.0.0/24.option-data.ntp-servers: <absent> → {\"data\":\"10.10.0.1\",\"name\":\"ntp-servers\"}", 1,
			"DHCP option 42 names the gateway's address as the NTP server of a network whose time service is on (the default)", "M34", `v1.1.0: DHCP\s+option\s+42`},
		{"target: .kea.Dhcp4.subnet4.10.20.0.0/24.option-data.ntp-servers: <absent> → {\"data\":\"10.20.0.1\",\"name\":\"ntp-servers\"}", 1,
			"DHCP option 42, as for IoT", "M34", `v1.1.0: DHCP\s+option\s+42`},
		// the DNS names of devices (issue #166): the proxy's configuration has the zones and reverse names; with no
		// dns.domain in the configuration both are empty, and no device gets a name
		{"target: .dns.zones: <absent> → []", 1, "the DNS proxy's zones of the networks' domains: none without dns.domain", "#166", `v1.1.0: no\s+DNS\s+names\s+of\s+devices`},
		{"target: .dns.reverse: <absent> → []", 1, "the DNS proxy's reverse names of devices: none without dns.domain", "#166", `v1.1.0: no\s+DNS\s+names\s+of\s+devices`},
		// the set of a hostname selector is kept while the fault is in force, also while no source of it has an address
		// (P7-CI-01, commit d480e42): small-mtu's device esp32-42 has no observed address in the harness, so v1.0.0
		// compiled no set for broker.example.com and the MTU fault would have missed the device's first answers. One
		// set: a second one, or a second block in the table, is one line too many
		{`/^target: \.target\.dns_sets: <absent> → \[\{"id":"dns_[0-9a-f]+","name":"dns_[0-9a-f]+_[0-9a-f]+","pattern":"broker\.example\.com"\}\]$/`, 1,
			"the DNS-derived set of the MTU fault's hostname exists before its device has an address", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		{`/^nftables: \+   set dns_[0-9a-f]+_[0-9a-f]+ \{$/`, 1, "that set in the nft table", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		{"nftables: +     type ipv4_addr . ipv4_addr", 1, "the type of that set (client and resolved address)", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		{"nftables: +     flags timeout", 1, "the flags of that set (its elements expire with the DNS answers)", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		// three ends of blocks: of that set, and of the chains fwd_classify and fwd_classify_lookup of M35b (below), which
		// a line of the diff cannot tell apart
		{"nftables: +   }", 3, "the end of that set, and of the two responder chains of M35b", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		// faults on forwarded connections (M35b, D43): the lab has an enabled forward, so the responder chains
		// classify its connections after the DNAT, and the mark chains of the faults count the direction of the
		// device from the mark's direction bit instead of the conntrack direction
		{`/^nftables: \+     \(meta mark & 65536\) 0 counter name "fault_[0-9a-f]+_up"$/`, 2, "a fault counts the device's upload by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: \+     \(meta mark & 65536\) 65536 counter name "fault_[0-9a-f]+_down"$/`, 2, "a fault counts the device's download by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: -     ct direction original counter name "fault_[0-9a-f]+_up"$/`, 2, "the upload counter by the conntrack direction is replaced", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: -     ct direction reply counter name "fault_[0-9a-f]+_down"$/`, 2, "the download counter by the conntrack direction is replaced", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +     ct direction original meta mark set (meta mark | 65536)", 1, "the responder sets the direction bit of download on the peer's packets (the conntrack original direction)", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +     ct direction reply meta mark set (meta mark & 4294901759)", 1, "and clears it on the device's answers (upload)", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: \+     ct reply ip saddr( \. ct original ip saddr)?( \. meta l4proto \. ct reply proto-src)? vmap @cls_dev(destport|dest|port)?_[0-9a-f]+$/`, 4,
			"the four lookups of a forwarded connection, keyed on the target, the peer and the target port", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: \+     ct status dnat ct original ip saddr != @classify_nets_[0-9a-f]+ ct reply ip saddr @classify_nets_[0-9a-f]+ goto fwd_classify_lookup$/`, 1,
			"only a connection a port forward translated is classified as responder", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +     type filter hook prerouting priority -90; policy accept;", 1, "the responder chain runs after the DNAT, before routing", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +   chain fwd_classify {", 1, "the responder chain", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +   chain fwd_classify_lookup {", 1, "its lookups", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
	},
	"v1.1.0": {
		// faults on forwarded connections (M35b, D43): the lab has an enabled forward, so the responder chains
		// classify its connections after the DNAT, and the mark chains of the faults count the direction of the
		// device from the mark's direction bit instead of the conntrack direction
		{`/^nftables: \+     \(meta mark & 65536\) 0 counter name "fault_[0-9a-f]+_up"$/`, 2, "a fault counts the device's upload by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: \+     \(meta mark & 65536\) 65536 counter name "fault_[0-9a-f]+_down"$/`, 2, "a fault counts the device's download by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: -     ct direction original counter name "fault_[0-9a-f]+_up"$/`, 2, "the upload counter by the conntrack direction is replaced", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: -     ct direction reply counter name "fault_[0-9a-f]+_down"$/`, 2, "the download counter by the conntrack direction is replaced", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +     ct direction original meta mark set (meta mark | 65536)", 1, "the responder sets the direction bit of download on the peer's packets (the conntrack original direction)", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +     ct direction reply meta mark set (meta mark & 4294901759)", 1, "and clears it on the device's answers (upload)", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: \+     ct reply ip saddr( \. ct original ip saddr)?( \. meta l4proto \. ct reply proto-src)? vmap @cls_dev(destport|dest|port)?_[0-9a-f]+$/`, 4,
			"the four lookups of a forwarded connection, keyed on the target, the peer and the target port", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^nftables: \+     ct status dnat ct original ip saddr != @classify_nets_[0-9a-f]+ ct reply ip saddr @classify_nets_[0-9a-f]+ goto fwd_classify_lookup$/`, 1,
			"only a connection a port forward translated is classified as responder", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +     type filter hook prerouting priority -90; policy accept;", 1, "the responder chain runs after the DNAT, before routing", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +   chain fwd_classify {", 1, "the responder chain", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +   chain fwd_classify_lookup {", 1, "its lookups", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"nftables: +   }", 2, "the ends of the two chains", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
	},
}

// releaseDataDifferences are the differences of what the API serves from the same data (a revision, an export, a run
// report): a field the API added, a changed representation.
var releaseDataDifferences = map[string][]expectedDifference{
	"v1.0.0": {
		{`/^view profiles: \.items\.[0-9a-f-]+: <absent> → \{"available":true,"builtin":true,"config":\{"description":"[^"]+","name":"time-[a-z0-9-]+","parts":\{"time":\{[^}]+\}\}\},"id":"[0-9a-f-]+"\}$/`, 8,
			"the eight built-in time profiles of the time faults are listed with the other built-in profiles", "M34", "v1.1.0: `time-\\*`"},
		{`/^view devices: \.items\.[0-9a-f-]+\.dns: <absent> → \{"derived":true,"name":"[a-z0-9-]+",("network":"[0-9a-f-]+",)?"status":"no_domain"\}$/`, 8,
			"a device shows the DNS name it would have; without dns.domain it has none (no_domain): the lab's eight devices", "#166", "v1.1.0: a\\s+device\\s+has\\s+a\\s+`dns`\\s+field"},
	},
}

// overlayDifferences are the differences of what the overlays the generator made change in the compiled output
// (checkOverlaysCompile), against what they changed in the release.
var overlayDifferences = map[string][]expectedDifference{
	"v1.0.0": {
		// the set of small-mtu's hostname (P7-CI-01, an entry of upgradeDifferences): this build has it before esp32-42 has
		// an address, v1.0.0 made it only when the lease gave it one. So in v1.0.0 the lease adds the set, here it only
		// adds esp32-42's address to the sources of the set that is there
		{`/^overlays: only the release: nftables: \+   set dns_[0-9a-f]+_[0-9a-f]+ \{$/`, 1, "the set of the MTU fault's hostname exists before its device has an address", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		{"overlays: only the release: nftables: +     type ipv4_addr . ipv4_addr", 1, "the type of that set", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		{"overlays: only the release: nftables: +     flags timeout", 1, "the flags of that set", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		// the end of that set is no difference any more: the chain fwd_classify_pmtu of M35b (below) adds a "}" in this build
		{`/^overlays: only the release: target: \.target\.dns_sets: <absent> → \[\{"id":"dns_[0-9a-f]+","name":"dns_[0-9a-f]+_[0-9a-f]+","pattern":"broker\.example\.com","sources":\["10\.10\.0\.42/32"\]\}\]$/`, 1,
			"that set in the target, which v1.0.0 made with the lease", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		{`overlays: only this build: target: .target.dns_sets[0].sources: <absent> → ["10.10.0.42/32"]`, 1,
			"the lease adds esp32-42's address to the sources of that set", "P7-CI-01", `v1.1.0: hostname\s+destination`},
		// option 42 (M34, an entry of upgradeDifferences) is in the reservation a DHCP action of bench-pc makes too: the
		// reservation carries the options of its network
		{`overlays: only the release: target: .kea.Dhcp4.subnet4.10.20.0.0/24.reservations[0]: <absent> → {"hw-address":"3c:52:82:00:00:07","option-data":[{"data":"10.20.0.1","name":"routers"},{"data":"10.20.0.1","name":"domain-name-servers"},{"always-send":true,"code":66,"data":"tftp.bench.test"}]}`, 1,
			"the reservation of bench-pc's DHCP action, as v1.0.0 made it", "M34", `v1.1.0: DHCP\s+option\s+42`},
		{`overlays: only this build: target: .kea.Dhcp4.subnet4.10.20.0.0/24.reservations[0]: <absent> → {"hw-address":"3c:52:82:00:00:07","option-data":[{"data":"10.20.0.1","name":"routers"},{"data":"10.20.0.1","name":"domain-name-servers"},{"data":"10.20.0.1","name":"ntp-servers"},{"always-send":true,"code":66,"data":"tftp.bench.test"}]}`, 1,
			"the same reservation with option 42, as Bench hands it out", "M34", `v1.1.0: DHCP\s+option\s+42`},
		// faults on forwarded connections (M35b, D43): with the lab's forward the mark and PMTU chains of the overlays'
		// faults count the device's direction by the mark's direction bit, and the PMTU faults have their lookups and the
		// hostname rule in the responder form
		{`/^overlays: only the release: nftables: \+     ct direction original counter name "(fault|pmtu)_[0-9a-f]+_up"$/`, 2, "the upload counter by the conntrack direction", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only the release: nftables: \+     ct direction reply counter name "(fault|pmtu)_[0-9a-f]+_down"$/`, 2, "the download counter by the conntrack direction", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     \(meta mark & 65536\) 0 counter name "(fault|pmtu)_[0-9a-f]+_up"$/`, 2, "the device's upload counted by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     \(meta mark & 65536\) 65536 counter name "(fault|pmtu)_[0-9a-f]+_down"$/`, 2, "the device's download counted by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     ct reply ip saddr( \. ct original ip saddr)?( \. meta l4proto \. ct reply proto-src)? vmap @pmtu_dev(destport|dest|port)?_[0-9a-f]+$/`, 4,
			"the four PMTU lookups of a forwarded connection", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     ct reply ip saddr @hsrc_[0-9a-f]+_[0-9a-f]+ ct reply ip saddr \. ct original ip saddr @dns_[0-9a-f]+_[0-9a-f]+ goto pmtu_[0-9a-f]+$/`, 1,
			"the hostname rule of the MTU fault in the responder form (target . peer)", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"overlays: only this build: nftables: +     jump fwd_classify_pmtu", 1, "the responder chain jumps to the PMTU lookups", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"overlays: only this build: nftables: +   chain fwd_classify_pmtu {", 1, "the PMTU lookups of the responder", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
	},
	"v1.1.0": {
		// faults on forwarded connections (M35b, D43): with the lab's forward the mark and PMTU chains of the overlays'
		// faults count the device's direction by the mark's direction bit, and the PMTU faults have their lookups and the
		// hostname rule in the responder form
		{`/^overlays: only the release: nftables: \+     ct direction original counter name "(fault|pmtu)_([0-9a-f]+|<the profile clock-in-2038 on Camera_Hall>)_up"$/`, 3, "the upload counter by the conntrack direction", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only the release: nftables: \+     ct direction reply counter name "(fault|pmtu)_([0-9a-f]+|<the profile clock-in-2038 on Camera_Hall>)_down"$/`, 3, "the download counter by the conntrack direction", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     \(meta mark & 65536\) 0 counter name "(fault|pmtu)_([0-9a-f]+|<the profile clock-in-2038 on Camera_Hall>)_up"$/`, 3, "the device's upload counted by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     \(meta mark & 65536\) 65536 counter name "(fault|pmtu)_([0-9a-f]+|<the profile clock-in-2038 on Camera_Hall>)_down"$/`, 3, "the device's download counted by the direction bit", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     ct reply ip saddr( \. ct original ip saddr)?( \. meta l4proto \. ct reply proto-src)? vmap @pmtu_dev(destport|dest|port)?_[0-9a-f]+$/`, 4,
			"the four PMTU lookups of a forwarded connection", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{`/^overlays: only this build: nftables: \+     ct reply ip saddr @hsrc_[0-9a-f]+_[0-9a-f]+ ct reply ip saddr \. ct original ip saddr @dns_[0-9a-f]+_[0-9a-f]+ goto pmtu_[0-9a-f]+$/`, 1,
			"the hostname rule of the MTU fault in the responder form (target . peer)", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"overlays: only this build: nftables: +     jump fwd_classify_pmtu", 1, "the responder chain jumps to the PMTU lookups", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"overlays: only this build: nftables: +   chain fwd_classify_pmtu {", 1, "the PMTU lookups of the responder", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
		{"overlays: only this build: nftables: +   }", 1, "the end of that chain", "M35b", `v1.2.0: Faults\s+apply\s+to\s+forwarded\s+connections`},
	},
}

var releaseTag = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.([0-9]+)$`)

// releaseSets returns the data of every release, oldest first.
func releaseSets(t *testing.T) []releaseSet {
	t.Helper()
	entries, err := os.ReadDir(releasesDir)
	if err != nil {
		t.Fatal(err)
	}
	var sets []releaseSet
	for _, e := range entries {
		if !e.IsDir() || !releaseTag.MatchString(e.Name()) {
			continue
		}
		s := releaseSet{name: e.Name(), dir: filepath.Join(releasesDir, e.Name())}
		raw, err := os.ReadFile(filepath.Join(s.dir, "manifest.json"))
		if err != nil {
			t.Fatalf("%s has no manifest: %v", s.dir, err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s.m); err != nil {
			t.Fatalf("%s/manifest.json: %v", s.dir, err)
		}
		if s.m.Release != s.name {
			t.Fatalf("%s/manifest.json is of %q", s.dir, s.m.Release)
		}
		sets = append(sets, s)
	}
	sort.Slice(sets, func(i, j int) bool { return semverLess(sets[i].name, sets[j].name) })
	if len(sets) == 0 {
		t.Fatalf("no release data in %s: the data of v1.0.0 is always there", releasesDir)
	}
	return sets
}

func semverLess(a, b string) bool {
	ma, mb := releaseTag.FindStringSubmatch(a), releaseTag.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return x < y
		}
	}
	return false
}

// copyReleaseData copies a release's data/ into a new directory: the test never opens the committed files themselves,
// which the store would migrate. git keeps no modes but the executable bit; the copy gets the gateway's own (0700
// directories, 0600 files).
func copyReleaseData(t *testing.T, s releaseSet) string {
	t.Helper()
	src := filepath.Join(s.dir, "data")
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// openReleaseSet opens a copy of a release's data with this build: the API clock a minute after the generator's
// last, the audit log's an hour after the data was written (the log and the runs are pruned by age: with the real
// clock the data would expire a year after it was written), the service namespace the data was written with, and the
// release's own full token as the default (never a new one: the test is that the old ones still work).
func openReleaseSet(t *testing.T, s releaseSet) (*gw, string) {
	t.Helper()
	g, root, _ := openReleaseSetWith(t, s, clock.NewFake(s.m.GeneratedAt.Add(time.Hour)))
	return g, root
}

// openReleaseSetWith is openReleaseSet with the audit log's clock given (nil: the real one); it also returns the API's clock.
func openReleaseSetWith(t *testing.T, s releaseSet, auditClock clock.Clock) (*gw, string, *clock.Fake) {
	t.Helper()
	root := copyReleaseData(t, s)
	apiClock := clock.NewFake(s.m.APIClock.End.Add(time.Minute))
	g := newGW(t, func(o *options) {
		o.root, o.apiClock, o.auditClock, o.serviceNS = root, apiClock, auditClock, s.m.Host.ServiceNS
		o.kernel = func(k *kernelsim.Kernel) { k.ServiceNamespace(s.m.Host.ServiceNS) }
	})
	if _, err := g.e.Barrier(context.Background()); err != nil {
		t.Fatal(err)
	}
	// the DNS service's configuration of a network with a domain (from v1.1.0 on) waits for the first observation of the
	// devices after the start, at most dnsHoldBack (10 s). The release data is of a gateway that had not observed its
	// devices (an observation gives a device with a fixed address that address, which the release's compile did not have),
	// and the harness observes only when asked: the API's clock moves past the wait instead
	apiClock.Advance(11 * time.Second)
	g.token = s.token(t, "rd-full")
	return g, root, apiClock
}

func (s releaseSet) token(t *testing.T, name string) string {
	t.Helper()
	for _, tk := range s.m.Tokens {
		if tk.Name == name {
			return tk.Value
		}
	}
	t.Fatalf("the manifest of %s has no token %s", s.name, name)
	return ""
}

func (s releaseSet) expected(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "expected", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// hasExpected reports whether the release wrote expected/<rel>: what a later release's generator records, an earlier one
// has not (ntp-config.json, from v1.1.0 on).
func (s releaseSet) hasExpected(rel string) bool {
	_, ok := s.m.Files["expected/"+rel]
	return ok
}

func (s releaseSet) expectedJSON(t *testing.T, rel string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(s.expected(t, rel), &v); err != nil {
		t.Fatalf("expected/%s: %v", rel, err)
	}
	return v
}

// listByID keys the items of a list response by their id, so that an item more or less (a new built-in profile) is
// one difference, not a shift of every item after it; and drops the counter epochs (withoutEpochs).
func listByID(v any) any {
	v = withoutEpochs(v)
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	items, ok := m["items"].([]any)
	if !ok {
		return v
	}
	keyed := map[string]any{}
	for _, it := range items {
		im, ok := it.(map[string]any)
		id, _ := im["id"].(string)
		if !ok || id == "" {
			return v
		}
		keyed[id] = im
	}
	out := map[string]any{}
	for k, x := range m {
		out[k] = x
	}
	out["items"] = keyed
	return out
}

// withoutEpochs drops every "epoch": the counters of a rule, a fault or a queue count from the generation the gateway
// last reset them at, which every start changes (the release's own restart too). It is no difference of the data.
func withoutEpochs(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if k != "epoch" {
				out[k] = withoutEpochs(e)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = withoutEpochs(e)
		}
		return out
	}
	return v
}

func decodeAny(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, truncate(b))
	}
	return v
}

// checkDifferences fails for every problem differenceProblems finds.
func checkDifferences(t *testing.T, list string, got []rdDifference, want []expectedDifference) {
	t.Helper()
	for _, p := range differenceProblems(list, got, want) {
		t.Error(p)
	}
}

// differenceProblems lists every difference that no entry of want matches, every entry that matches none (a stale
// entry: the difference is gone, so is the reason to list it), and every entry that matches another number of
// differences than its Count. A difference counts for the first entry it matches.
func differenceProblems(list string, got []rdDifference, want []expectedDifference) []string {
	used := make([][]string, len(want))
	var unexpected, problems []string
	for _, d := range got {
		found := false
		for i, w := range want {
			if rdMatches(w.Pattern, d) {
				used[i], found = append(used[i], d.String()), true
				break
			}
		}
		if !found {
			unexpected = append(unexpected, d.String())
		}
	}
	if len(unexpected) > 0 {
		problems = append(problems, fmt.Sprintf("%d differences that %s does not list (a bug to fix, or an entry with its reason and a line in the release notes):\n%s",
			len(unexpected), list, strings.Join(unexpected, "\n")))
	}
	for i, w := range want {
		switch {
		case w.Count < 1:
			problems = append(problems, fmt.Sprintf("%s lists %q without the number of differences it matches", list, w.Pattern))
		case len(used[i]) == 0:
			problems = append(problems, fmt.Sprintf("%s lists %q, which matches no difference any more: remove it", list, w.Pattern))
		case len(used[i]) != w.Count:
			problems = append(problems, fmt.Sprintf("%s lists %q for %d differences, and it matches %d (more is a regression that looks like the accepted change, fewer a change that is partly gone):\n%s",
				list, w.Pattern, w.Count, len(used[i]), strings.Join(used[i], "\n")))
		}
	}
	return problems
}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func pemSHA256(t *testing.T, b []byte) string {
	t.Helper()
	blk, _ := pem.Decode(b)
	if blk == nil {
		t.Fatalf("not PEM: %s", truncate(b))
	}
	return sha256Hex(blk.Bytes)
}

// Every accepted difference of an upgrade (upgradeDifferences, releaseDataDifferences, overlayDifferences) is a change
// users see on an update, so the release that brings it says so: its Notes name the release and what the section
// "## Upgrading from <the release of the data>" of that release's notes matches. A new entry without a line in the
// release notes fails here, and so does a line that was deleted from them.
func TestEveryAcceptedDifferenceOfAnUpgradeIsInTheReleaseNotes(t *testing.T) {
	for _, list := range []struct {
		name    string
		entries map[string][]expectedDifference
	}{{"upgradeDifferences", upgradeDifferences}, {"releaseDataDifferences", releaseDataDifferences}, {"overlayDifferences", overlayDifferences}} {
		for release, entries := range list.entries {
			for _, e := range entries {
				for _, p := range releaseNotesProblems(release, e) {
					t.Errorf("%s[%s] %q: %s", list.name, release, e.Pattern, p)
				}
			}
		}
	}
}

// releaseNotesProblems says what is wrong with the Notes of an entry for the data of release.
func releaseNotesProblems(release string, e expectedDifference) []string {
	rel, re, ok := strings.Cut(e.Notes, ": ")
	if !ok || !releaseTag.MatchString(rel) || re == "" {
		return []string{fmt.Sprintf(`Notes %q is not "<release>: <regexp>" (the release notes that say what the change does)`, e.Notes)}
	}
	if !semverLess(release, rel) {
		return []string{fmt.Sprintf("the change is in the notes of %s, which is not after %s", rel, release)}
	}
	file := filepath.Join("..", "..", "docs", "release-notes", rel+".md")
	notes, err := os.ReadFile(file)
	if err != nil {
		return []string{fmt.Sprintf("the release notes of %s: %v", rel, err)}
	}
	section := releaseNotesSection(string(notes), "Upgrading from "+strings.TrimPrefix(release, "v"))
	if section == "" {
		return []string{fmt.Sprintf("%s has no section \"## Upgrading from %s\"", file, strings.TrimPrefix(release, "v"))}
	}
	pattern, err := regexp.Compile(`(?s)` + re)
	if err != nil {
		return []string{fmt.Sprintf("Notes: %v", err)}
	}
	if !pattern.MatchString(section) {
		return []string{fmt.Sprintf("the section \"## Upgrading from %s\" of %s does not say what %q matches (%s)", strings.TrimPrefix(release, "v"), file, re, e.Reason)}
	}
	return nil
}

// releaseNotesSection returns the section of a Markdown text under the heading "## <title>", up to the next heading of
// that level, or "".
func releaseNotesSection(text, title string) string {
	_, rest, ok := strings.Cut("\n"+text, "\n## "+title+"\n")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, "\n## "); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

// The test of the release notes finds what it is meant to find: an entry without notes, notes of the wrong release,
// a sentence that is not in the section.
func TestTheCheckOfTheReleaseNotesRefusesAnEntryTheNotesDoNotName(t *testing.T) {
	ok := expectedDifference{Pattern: "x", Reason: "r", Notes: `v1.1.0: DHCP\s+option\s+42`}
	if p := releaseNotesProblems("v1.0.0", ok); len(p) != 0 {
		t.Fatalf("an entry the notes name: %v", p)
	}
	for name, e := range map[string]expectedDifference{
		"no notes":                  {Pattern: "x"},
		"no regexp":                 {Pattern: "x", Notes: "v1.1.0"},
		"the release of the data":   {Pattern: "x", Notes: `v1.0.0: DHCP\s+option\s+42`},
		"a release without notes":   {Pattern: "x", Notes: `v9.9.9: DHCP\s+option\s+42`},
		"a sentence the notes lack": {Pattern: "x", Notes: `v1.1.0: the\s+default\s+lease\s+time\s+is\s+now`},
		"outside the section":       {Pattern: "x", Notes: `v1.1.0: Time\s+faults\s+and\s+an\s+NTP\s+server`},
	} {
		if p := releaseNotesProblems("v1.0.0", e); len(p) != 1 {
			t.Errorf("%s: %v", name, p)
		}
	}
}

// The committed data is what its generator wrote: every file has the hash of the manifest, and there is no other
// file. A change by hand (or a line-ending conversion: .gitattributes keeps the bytes) is seen here, by name.
func TestTheReleaseDataIsAsItsGeneratorWroteIt(t *testing.T) {
	for _, s := range releaseSets(t) {
		t.Run(s.name, func(t *testing.T) {
			if len(s.m.Files) == 0 {
				t.Fatal("the manifest lists no files")
			}
			seen := map[string]bool{}
			for _, sub := range []string{"data", "expected"} {
				err := filepath.WalkDir(filepath.Join(s.dir, sub), func(p string, d fs.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return err
					}
					rel, _ := filepath.Rel(s.dir, p)
					rel = filepath.ToSlash(rel)
					seen[rel] = true
					want, ok := s.m.Files[rel]
					if !ok {
						t.Errorf("%s is not in the manifest", rel)
						return nil
					}
					b, err := os.ReadFile(p)
					if err != nil {
						return err
					}
					if got := sha256Hex(b); got != want {
						t.Errorf("%s has changed since it was written (sha256 %s, the manifest has %s): release data is written by tools/releasedata/generate.sh, never by hand", rel, got, want)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			for f := range s.m.Files {
				if !seen[f] {
					t.Errorf("%s of the manifest is missing", f)
				}
			}
		})
	}
}

// The reopen compiles the old configuration on the simulated host of the harness. If the harness's host changed
// (a link, a MAC, an address), every comparison of the compiled output would fail for a reason that is no upgrade:
// this test names it instead. Fix the harness (or map the host), never write the release data again.
func TestTheSimulatedHostIsTheOneTheReleaseDataWasWrittenOn(t *testing.T) {
	for _, s := range releaseSets(t) {
		t.Run(s.name, func(t *testing.T) {
			g := newGW(t, func(o *options) { o.serviceNS = s.m.Host.ServiceNS })
			g.k.ServiceNamespace(s.m.Host.ServiceNS)
			snap, err := g.e.Barrier(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			hostJSON, _ := json.Marshal(snap.Host)
			g.finishSetup()
			names, _ := g.do("GET", "/system/certificate", nil, nil, nil).json(t)["dns_names"].([]any)
			var tlsNames []string
			for _, n := range names {
				tlsNames = append(tlsNames, n.(string))
			}
			got, err := rdHostOf(hostJSON, s.m.Host.ServiceNS, tlsNames)
			if err != nil {
				t.Fatal(err)
			}
			want, _ := json.MarshalIndent(s.m.Host, "", "  ")
			have, _ := json.MarshalIndent(got, "", "  ")
			if !bytes.Equal(want, have) {
				t.Errorf("the harness's host is not the one %s's data was written on:\n%s",
					s.name, strings.Join(func() []string {
						var out []string
						for _, d := range rdLineDiff("host", string(want), string(have)) {
							out = append(out, d.What)
						}
						return out
					}(), "\n"))
			}
		})
	}
}

// An update: this build opens the data of every earlier release and comes up with all of it. The order matters: first
// what the data compiles to, before anything changes the state; then what is read; then what changes it (tokens,
// login).
func TestTheDataOfEveryEarlierReleaseOpensWithThisBuild(t *testing.T) {
	for _, s := range releaseSets(t) {
		t.Run(s.name, func(t *testing.T) {
			g, root := openReleaseSet(t, s)
			var shown []rdDifference // what the API serves differently from the same data (releaseDataDifferences)

			t.Run("the store was migrated with a backup of each file", func(t *testing.T) {
				checkMigration(t, s, root)
			})

			t.Run("no safe mode, the same active revision applied", func(t *testing.T) {
				st := g.do("GET", "/state", nil, nil, nil).json(t)
				la, _ := st["last_apply"].(map[string]any)
				if st["safe_mode"] != false || st["active_revision"] != float64(s.m.Revisions.Active) || la == nil ||
					la["result"] != "ok" || la["revision"] != float64(s.m.Revisions.Active) {
					b, _ := json.MarshalIndent(st, "", "  ")
					t.Fatalf("the gateway did not come up with revision %d:\n%s", s.m.Revisions.Active, b)
				}
				if lkg := st["last_known_good"]; lkg != float64(s.m.Revisions.LastKnownGood) {
					t.Errorf("last known good %v, the release had %d", lkg, s.m.Revisions.LastKnownGood)
				}
				if st["pending_confirm"] != nil {
					t.Errorf("a revision waits for its confirmation: %v", st["pending_confirm"])
				}
				// the counter goes on above what the release reserved: a generation is never handed out twice
				if gen, err := strconv.ParseFloat(s.m.Generation, 64); err != nil || st["generation"].(float64) <= gen {
					t.Errorf("generation %v, the release had reserved up to %s", st["generation"], s.m.Generation)
				}
			})

			t.Run("the active revision compiles to what the release applied, but for the listed differences", func(t *testing.T) {
				checkCompiledOutput(t, g, s, root)
			})

			t.Run("the revision history", func(t *testing.T) {
				list := g.do("GET", "/revisions", nil, nil, nil)
				if list.Status != 200 {
					t.Fatalf("%d %s", list.Status, list.Body)
				}
				shown = append(shown, rdJSONDiff("revisions", "", listByID(s.expectedJSON(t, "revisions.json")), listByID(decodeAny(t, list.Body)))...)
				got := map[int64]string{}
				for _, it := range list.json(t)["items"].([]any) {
					m := it.(map[string]any)
					got[int64(m["id"].(float64))] = m["status"].(string)
				}
				for _, h := range s.m.Revisions.History {
					if got[h.ID] != h.Status {
						t.Errorf("revision %d is %q, the release left it %q", h.ID, got[h.ID], h.Status)
					}
				}
				if len(got) != len(s.m.Revisions.History) {
					t.Errorf("%d revisions, the release had %d: %v", len(got), len(s.m.Revisions.History), got)
				}
				for _, id := range s.m.Revisions.Discarded {
					if _, ok := got[id]; ok {
						t.Errorf("the discarded revision %d is back", id)
					}
					if r := g.do("GET", "/revisions/"+itoa(id), nil, nil, nil); r.Status != 404 {
						t.Errorf("GET /revisions/%d of a discarded revision: %d", id, r.Status)
					}
				}
			})

			t.Run("every revision field by field, valid for this build", func(t *testing.T) {
				for _, h := range s.m.Revisions.History {
					r := g.do("GET", "/revisions/"+itoa(h.ID), nil, nil, nil)
					if r.Status != 200 {
						t.Errorf("GET /revisions/%d: %d %s", h.ID, r.Status, r.Body)
						continue
					}
					got := r.json(t)
					shown = append(shown, rdJSONDiff("revision "+itoa(h.ID), "", s.expectedJSON(t, "revisions/"+itoa(h.ID)+".json"), any(got))...)
					if cfg, _ := got["configuration"].(map[string]any); cfg == nil || cfg["schema_version"] != float64(s.m.ConfigurationSchemaVersion) {
						t.Errorf("revision %d: the configuration's schema_version is not %d", h.ID, s.m.ConfigurationSchemaVersion)
					}
					// what GET /revisions/{id} and POST /revisions decode with: strict, every field known
					if _, _, err := g.st.Get(h.ID); err != nil {
						t.Errorf("revision %d does not validate with this build: %v", h.ID, err)
					}
					// and what POST /revisions checks a document with: the schema, Normalize and Validate of this build. A
					// stored revision is applied (and a rollback cloned) without being validated again, so a rule this
					// build tightened would let the gateway run a configuration it calls invalid, and the user's next
					// change would fail on a field they did not touch
					cfg, _ := got["configuration"].(map[string]any)
					raw, err := json.Marshal(cfg)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := domain.NewCandidate(nil, raw, domain.FormatJSON, domain.CandidateFull, s.m.APIClock.End.Add(time.Minute),
						domain.WithUIPort(g.e.DefaultUIPort())); err != nil {
						t.Errorf("revision %d (%s) is not valid for this build: %v", h.ID, h.Status, err)
					}
				}
				if bad, err := g.st.Verify(); err != nil || len(bad) > 0 {
					t.Errorf("the store has corrupt revisions: %v %v", bad, err)
				}
				active := itoa(s.m.Revisions.Active)
				y := g.do("GET", "/revisions/"+active+"/export?format=yaml", nil, nil, nil)
				if y.Status != 200 {
					t.Fatalf("the YAML export: %d %s", y.Status, y.Body)
				}
				shown = append(shown, rdLineDiff("export yaml", string(s.expected(t, "active.yaml")), string(y.Body))...)
				j := g.do("GET", "/revisions/"+active+"/export?format=json&include_secrets=true", nil, nil, nil)
				if j.Status != 200 {
					t.Fatalf("the JSON export with the secrets: %d %s", j.Status, j.Body)
				}
				shown = append(shown, rdJSONDiff("export json", "", s.expectedJSON(t, "active-secrets.json"), decodeAny(t, j.Body))...)
			})

			t.Run("every object view lists the objects of the active revision", func(t *testing.T) {
				for view, ids := range s.m.ObjectIDs {
					r := g.do("GET", "/"+view, nil, nil, nil)
					if r.Status != 200 {
						t.Errorf("GET /%s: %d %s", view, r.Status, r.Body)
						continue
					}
					got := map[string]bool{}
					builtin := map[string]bool{}
					for _, it := range r.json(t)["items"].([]any) {
						m := it.(map[string]any)
						got[m["id"].(string)] = true
						builtin[m["id"].(string)] = m["builtin"] == true
					}
					known := map[string]bool{}
					for _, id := range ids {
						known[id] = true
						if !got[id] {
							t.Errorf("GET /%s does not list %s", view, id)
						}
					}
					// a later build may bring more built-in profiles; everything else is what the release listed
					for id := range got {
						if !known[id] && !builtin[id] {
							t.Errorf("GET /%s lists %s, which the release did not", view, id)
						}
					}
					shown = append(shown, rdJSONDiff("view "+view, "", listByID(s.expectedJSON(t, "views/"+view+".json")), listByID(decodeAny(t, r.Body)))...)
				}
				for name, id := range s.m.Networks {
					r := g.do("GET", "/networks/"+id, nil, nil, nil)
					if r.Status != 200 {
						t.Errorf("GET /networks/%s (%s): %d", id, name, r.Status)
						continue
					}
					shown = append(shown, rdJSONDiff("network "+name, "", withoutEpochs(s.expectedJSON(t, "networks/"+id+".json")), withoutEpochs(decodeAny(t, r.Body)))...)
				}
			})

			t.Run("the same test CA, the same HTTPS certificate", func(t *testing.T) {
				ca := g.do("GET", "/tls/ca", nil, nil, nil)
				if ca.Status != 200 || !bytes.Equal(ca.Body, s.expected(t, "tls-ca.pem")) || pemSHA256(t, ca.Body) != s.m.TestCASHA256 {
					t.Errorf("the test CA changed with the update (devices that trust it would no longer trust the gateway):\n%s", ca.Body)
				}
				for _, f := range []string{"tlsca/test-ca.pem", "tlsca/test-ca.key", "tlsca/unknown-ca.pem", "tlsca/unknown-ca.key", "secrets/tls/cert.pem", "secrets/tls/key.pem", "secrets/tls/ui.pem"} {
					got, err := os.ReadFile(filepath.Join(root, f))
					if err != nil || sha256Hex(got) != s.m.Files["data/"+f] {
						t.Errorf("%s changed on disk with the update: %v", f, err)
					}
				}
				unknown, _ := os.ReadFile(filepath.Join(root, "tlsca", "unknown-ca.pem"))
				if pemSHA256(t, unknown) != s.m.UnknownCASHA256 {
					t.Error("the unknown CA changed")
				}
				cert := g.do("GET", "/system/certificate", nil, nil, nil)
				if cert.Status != 200 || cert.json(t)["fingerprint_sha256"] != s.m.HTTPSCertificateSHA256 {
					t.Errorf("the installed HTTPS certificate is not presented any more: %d %s", cert.Status, cert.Body)
				}
				shown = append(shown, rdJSONDiff("certificate", "", s.expectedJSON(t, "certificate.json"), decodeAny(t, cert.Body))...)
			})

			t.Run("the same WireGuard keys and exports", func(t *testing.T) {
				for id, pk := range s.m.WireGuard {
					if got := wireGuardPublicKey(t, g, s, id); got != pk {
						t.Errorf("the public key of %s is %q, the release had %q: every peer would have to be set up again", id, got, pk)
					}
				}
				// the last answer of the release for a path is the state it left (an export_once client: no private key)
				last := map[string]int{}
				for i, e := range s.m.WireGuardExports {
					last[e.Path] = i
				}
				for i, e := range s.m.WireGuardExports {
					if last[e.Path] != i {
						continue
					}
					r := g.do("GET", e.Path, nil, nil, nil)
					if r.Status != e.Status {
						t.Errorf("GET %s: %d, the release answered %d", e.Path, r.Status, e.Status)
						continue
					}
					// byte for byte: a configuration without dns.domain exports the same DNS line as before (issue #166)
					shown = append(shown, rdLineDiff("export "+e.File, string(s.expected(t, e.File)), string(r.Body))...)
				}
				for _, id := range s.m.ExportOnceExported {
					raw, err := os.ReadFile(filepath.Join(root, "secrets", "wireguard", id+".json"))
					if err != nil || bytes.Contains(raw, []byte("private_key")) {
						t.Errorf("the private key of %s (export_once, exported) is back: %v %s", id, err, raw)
					}
				}
				// an export_once client the release never exported still has its private key: its one export is to come
				for _, c := range unexportedExportOnceClients(t, s) {
					if storedPrivateKey(t, root, c.id) == "" {
						t.Errorf("the private key of %s (export_once, never exported) is gone: its one export cannot be made", c.id)
					}
				}
			})

			t.Run("the old runs and captures are readable", func(t *testing.T) {
				list := g.do("GET", "/runs", nil, nil, nil)
				if list.Status != 200 {
					t.Fatalf("GET /runs: %d %s", list.Status, list.Body)
				}
				shown = append(shown, rdJSONDiff("runs", "", listByID(s.expectedJSON(t, "runs.json")), listByID(decodeAny(t, list.Body)))...)
				for _, run := range s.m.Runs {
					if got := g.run(run.ID); got["status"] != run.Status {
						t.Errorf("run %s is %v, it %s", run.ID, got["status"], run.Status)
					}
					for _, f := range []string{"report.json", "report.xml", "events"} {
						r := g.do("GET", "/runs/"+run.ID+"/"+f, nil, nil, nil)
						if r.Status != 200 {
							t.Errorf("GET /runs/%s/%s: %d %s", run.ID, f, r.Status, r.Body)
							continue
						}
						want := s.expected(t, "runs/"+run.ID+"/"+f)
						if f == "report.json" {
							shown = append(shown, rdJSONDiff("run "+f, "", decodeAny(t, want), decodeAny(t, r.Body))...)
						} else {
							shown = append(shown, rdLineDiff("run "+f, string(want), string(r.Body))...)
						}
					}
				}
				for _, id := range s.m.Captures {
					r := g.do("GET", "/captures/"+id, nil, nil, nil)
					if r.Status != 200 {
						t.Errorf("GET /captures/%s: %d %s", id, r.Status, r.Body)
						continue
					}
					shown = append(shown, rdJSONDiff("capture", "", s.expectedJSON(t, "captures/"+id+".json"), decodeAny(t, r.Body))...)
					if d := g.do("GET", "/captures/"+id+"/download", nil, nil, nil); d.Status != 200 {
						t.Errorf("the capture %s cannot be downloaded: %d %s", id, d.Status, d.Body)
					}
				}
			})

			t.Run("the audit log is kept", func(t *testing.T) {
				checkAuditKept(t, g, s)
			})

			// GET /audit/export is from v1.2.0 on; no skip for the releases before, as the job of the real kernel fails on a skip
			if s.m.AuditExport.Path != "" {
				t.Run("the export of the audit log has the lines the release exported", func(t *testing.T) {
					r := g.do("GET", s.m.AuditExport.Path, nil, nil, nil)
					if r.Status != 200 {
						t.Fatalf("GET %s: %d %s", s.m.AuditExport.Path, r.Status, r.Body)
					}
					shown = append(shown, rdLineDiff("audit export", string(s.expected(t, s.m.AuditExport.File)), string(r.Body))...)
				})
			}

			t.Run("an idempotency key of the release is still answered", func(t *testing.T) {
				body := s.expected(t, s.m.Idempotency.BodyFile)
				if sha256Hex(body) != s.m.Idempotency.BodySHA256 {
					t.Fatal("the body of the idempotent request is not the one the manifest names")
				}
				h := map[string]string{"Content-Type": "application/json", "If-Match": s.m.Idempotency.IfMatch, "Idempotency-Key": s.m.Idempotency.Key}
				g.token = s.token(t, s.m.Idempotency.Token)
				r := g.do("POST", s.m.Idempotency.Path, body, h, nil)
				if r.Status != 201 || r.Header.Get("Idempotent-Replay") != "true" || !bytes.Equal(r.Body, s.expected(t, "idempotency/response.json")) {
					t.Errorf("the retry of the release's request is not answered from the stored response: %d %v\n%s", r.Status, r.Header, r.Body)
				}
				var doc map[string]any
				if err := json.Unmarshal(body, &doc); err != nil {
					t.Fatal(err)
				}
				doc["uplink"].(map[string]any)["gateway"] = "203.0.113.13"
				other, _ := json.Marshal(doc)
				c := g.do("POST", s.m.Idempotency.Path, other, h, nil)
				if c.Status != 422 || c.code(t) != "idempotency_conflict" {
					t.Errorf("the same key with another body: %d %s", c.Status, c.Body)
				}
				if n := len(g.do("GET", "/revisions", nil, nil, nil).json(t)["items"].([]any)); n != len(s.m.Revisions.History) {
					t.Errorf("the retry made a revision: %d revisions", n)
				}
			})

			// from here on the test changes the state

			t.Run("the faults the release keeps as overlays compile as they did, but for the listed differences", func(t *testing.T) {
				checkOverlaysCompile(t, g, s, root)
			})

			t.Run("an export_once client the release never exported is exported once", func(t *testing.T) {
				for _, c := range unexportedExportOnceClients(t, s) {
					key := storedPrivateKey(t, root, c.id)
					path := "/networks/" + c.network + "/clients/" + c.id + "/export"
					first := g.do("GET", path, nil, nil, nil)
					if first.Status != 200 || key == "" || !strings.Contains(string(first.Body), "PrivateKey = "+key+"\n") {
						t.Errorf("the first export of %s does not have the private key the release generated: %d\n%s", c.id, first.Status, first.Body)
					}
					second := g.do("GET", path, nil, nil, nil)
					if second.Status != 200 || !strings.Contains(string(second.Body), "PrivateKey = <") {
						t.Errorf("the second export of %s (export_once) still has a private key: %d\n%s", c.id, second.Status, second.Body)
					}
					if storedPrivateKey(t, root, c.id) != "" {
						t.Errorf("the private key of %s (export_once) is kept after its export", c.id)
					}
				}
			})

			t.Run("every token authenticates with its scope", func(t *testing.T) {
				checkTokens(t, g, s)
			})

			t.Run("the admin logs in with the password of the release", func(t *testing.T) {
				// the release stored the hash with the cost of a real installation (auth.DefaultHashParams), and this
				// harness is configured with the test cost (auth.FastHashParams): the login proves that a hash is checked
				// with the parameters it carries, not with what the build would hash a new password with
				var stored struct {
					PasswordHash string `json:"password_hash"`
				}
				if err := json.Unmarshal(s.expectedData(t, "secrets/auth/auth.json"), &stored); err != nil {
					t.Fatal(err)
				}
				fast := fmt.Sprintf("$m=%d,t=%d,p=%d$", auth.FastHashParams.Memory, auth.FastHashParams.Time, auth.FastHashParams.Threads)
				if stored.PasswordHash == "" || strings.Contains(stored.PasswordHash, fast) {
					t.Errorf("the release data's password hash has the harness's test cost %s, not the cost of an installation: %q", fast, stored.PasswordHash)
				}
				g.token = ""
				noAuth := map[string]string{"Authorization": ""}
				if r := g.do("POST", "/auth/login", map[string]any{"password": s.m.AdminPassword}, noAuth, nil); r.Status != 200 && r.Status != 204 {
					t.Errorf("login with the password of the release: %d %s", r.Status, r.Body)
				}
				if r := g.do("POST", "/auth/login", map[string]any{"password": s.m.PreviousAdminPassword}, noAuth, nil); r.Status != 401 {
					t.Errorf("login with the password the release had replaced: %d %s", r.Status, r.Body)
				}
			})

			t.Run("what this build writes to the audit log comes after the release's", func(t *testing.T) {
				g.token = s.token(t, "rd-full")
				checkAuditContinues(t, g, s)
			})

			checkDifferences(t, "releaseDataDifferences["+s.name+"]", shown, releaseDataDifferences[s.name])
		})
	}
}

// checkMigration: the store's files are at this build's schema version. A release that wrote an older one left a
// backup of each file (<file>.bak-v<old>, byte-equal to what the release wrote), and the migrated file differs from it
// only in that number; a release of this version left files this build does not touch.
func checkMigration(t *testing.T, s releaseSet, root string) {
	t.Helper()
	var files []string
	for f := range s.m.Files {
		if strings.HasPrefix(f, "data/revisions/") && strings.HasSuffix(f, ".json") {
			files = append(files, strings.TrimPrefix(f, "data/"))
		}
	}
	sort.Strings(files)
	if len(files) < 3 {
		t.Fatalf("the release data has %d files of the store", len(files))
	}
	for _, f := range files {
		orig := s.expectedData(t, f)
		cur, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(cur, &top); err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if v := string(top["schema_version"]); v != strconv.Itoa(store.SchemaVersion) {
			t.Errorf("%s has schema_version %s, this build writes %d", f, v, store.SchemaVersion)
		}
		backup := filepath.Join(root, f+".bak-v"+strconv.Itoa(s.m.StoreSchemaVersion))
		if s.m.StoreSchemaVersion == store.SchemaVersion {
			if _, err := os.Stat(backup); err == nil {
				t.Errorf("%s has a backup although nothing was migrated", f)
			}
			if f != "revisions/config.json" && !bytes.Equal(cur, orig) {
				t.Errorf("%s changed although its version is this build's", f)
			}
			continue
		}
		b, err := os.ReadFile(backup)
		if err != nil || !bytes.Equal(b, orig) {
			t.Errorf("%s was migrated without a backup of what the release wrote: %v", f, err)
		}
		if strings.Contains(f, "revisions/revisions/") && !strings.HasSuffix(f, ".status.json") {
			// a revision file is never written again: it is what the release wrote with the number at its top (the first
			// member) raised, byte for byte, so its checksum over the configuration's bytes holds
			from := fmt.Sprintf("{\n  \"schema_version\": %d,", s.m.StoreSchemaVersion)
			to := fmt.Sprintf("{\n  \"schema_version\": %d,", store.SchemaVersion)
			if !bytes.HasPrefix(orig, []byte(from)) || !bytes.Equal(cur, bytes.Replace(orig, []byte(from), []byte(to), 1)) {
				t.Errorf("%s: the migration changed more than the schema version at its top", f)
			}
		}
	}
	if s.m.StoreSchemaVersion == store.SchemaVersion {
		matches, _ := filepath.Glob(filepath.Join(root, "revisions", "*.bak-*"))
		more, _ := filepath.Glob(filepath.Join(root, "revisions", "revisions", "*.bak-*"))
		if len(matches)+len(more) > 0 {
			t.Errorf("backups although nothing was migrated: %v %v", matches, more)
		}
	}
}

func (s releaseSet) expectedData(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "data", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// checkCompiledOutput compares what this build compiles and applies for the release's active revision with what the
// release did: the kernel state (GET /state/linux) and the projection of the target (Kea, the DNS service, the rest of
// the target). The differences must be exactly upgradeDifferences[release]. On top, the defaults that changed since
// v1.0.0 are asserted by name for a configuration that names no domain.
func checkCompiledOutput(t *testing.T, g *gw, s releaseSet, root string) {
	t.Helper()
	ctx := context.Background()
	var diffs []rdDifference

	linux := g.do("GET", "/state/linux", nil, nil, nil)
	if linux.Status != 200 {
		t.Fatalf("GET /state/linux: %d %s", linux.Status, linux.Body)
	}
	old := s.expectedJSON(t, "linux.json").(map[string]any)
	cur := linux.json(t)
	for _, k := range []string{"nftables", "tc", "routes", "wireguard"} {
		o, _ := old[k].(string)
		c, _ := cur[k].(string)
		diffs = append(diffs, rdLineDiff(k, o, c)...)
	}
	// the lines of tc (a filter carries its priority), the routes (longest prefix) and the WireGuard peers have no order
	// that is behaviour; the rules of an nft chain have
	o, _ := old["nftables"].(string)
	c, _ := cur["nftables"].(string)
	diffs = append(diffs, rdChainOrderDiff("nftables", o, c)...)

	pv, err := g.e.Preview(ctx, s.m.Revisions.Active)
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, p := range pv.Target.Problems {
		problems = append(problems, string(p.Severity)+" "+p.Code+": "+p.Message)
	}
	if strings.Join(problems, "\n") != strings.Join(s.m.Problems, "\n") {
		t.Errorf("the problems of the active revision are\n%s\nthe release had\n%s", strings.Join(problems, "\n"), strings.Join(s.m.Problems, "\n"))
	}
	targetJSON, err := json.Marshal(pv.Target)
	if err != nil {
		t.Fatal(err)
	}
	var keaDoc map[string]any
	if pv.Target.Kea != nil {
		if keaDoc, err = pv.Target.Kea.Config.Document(); err != nil {
			t.Fatal(err)
		}
	}
	// what the engine gave the DHCP server is what Preview compiles: the projection is of what runs
	applied := g.dhcp.lastApplied()
	if (applied == nil) != (pv.Target.Kea == nil) {
		t.Fatalf("the DHCP server was given %v, Preview compiles %v", applied != nil, pv.Target.Kea != nil)
	}
	if applied != nil {
		appliedDoc, err := applied.Config.Document()
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(appliedDoc)
		p, _ := json.Marshal(keaDoc)
		if !bytes.Equal(a, p) {
			t.Errorf("the DHCP server runs another configuration than Preview compiles:\n%s\n%s", a, p)
		}
	}
	dns := serviceGet(t, g, filepath.Join(root, s.m.ServiceTokenFile), "/internal/dns/config")
	delete(dns, "generation")
	proj, err := rdProjectTarget(targetJSON, keaDoc, dns)
	if err != nil {
		t.Fatal(err)
	}
	projJSON, _ := json.Marshal(proj)
	diffs = append(diffs, rdJSONDiff("target", "", s.expectedJSON(t, "target.json"), decodeAny(t, projJSON))...)
	tlsCfg := serviceGet(t, g, filepath.Join(root, s.m.ServiceTokenFile), "/internal/tls/config")
	delete(tlsCfg, "generation")
	tlsJSON, _ := json.Marshal(tlsCfg)
	diffs = append(diffs, rdJSONDiff("tls", "", s.expectedJSON(t, "tls-config.json"), decodeAny(t, tlsJSON))...)
	if s.hasExpected("ntp-config.json") {
		ntpJSON, _ := json.Marshal(rdProjectNTP(serviceGet(t, g, filepath.Join(root, s.m.ServiceTokenFile), "/internal/ntp/config")))
		diffs = append(diffs, rdJSONDiff("ntp", "", s.expectedJSON(t, "ntp-config.json"), decodeAny(t, ntpJSON))...)
	}
	checkDifferences(t, "upgradeDifferences["+s.name+"]", diffs, upgradeDifferences[s.name])

	// the defaults that changed since v1.0.0, by name (D38, issue #166): a network that names its domain in the DHCP
	// options still hands it out; a network that names none hands out no domain (option 15), and no device gets a
	// name in DNS, as before the update
	if s.name == "v1.0.0" {
		subnets := keaSubnets(t, keaDoc)
		if got := keaOption(subnets["10.10.0.0/24"], "domain-name"); got != "iot.test" {
			t.Errorf("IoT (options.domain iot.test) hands out the domain %q", got)
		}
		if got, ok := subnets["10.20.0.0/24"]; !ok || keaOption(got, "domain-name") != "" {
			t.Errorf("Bench (no domain anywhere) hands out a domain: %v", got)
		}
		// a custom option of the release is handed out as it was, always sent
		if got := keaOption(subnets["10.20.0.0/24"], "code 66"); got != "tftp.bench.test" {
			t.Errorf("Bench hands out the custom option 66 as %q, the release as tftp.bench.test", got)
		}
		// what the release notes say about the time service (M34): option 42 with the gateway's address, on every LAN
		for subnet, gateway := range map[string]string{"10.10.0.0/24": "10.10.0.1", "10.20.0.0/24": "10.20.0.1"} {
			if got := keaOption(subnets[subnet], "ntp-servers"); got != gateway {
				t.Errorf("%s hands out the NTP servers %q, not the gateway's address %s", subnet, got, gateway)
			}
		}
		if z, _ := dns["zones"].([]any); len(z) != 0 {
			t.Errorf("a configuration without dns.domain serves names of devices: %v", z)
		}
		if r, _ := dns["reverse"].([]any); len(r) != 0 {
			t.Errorf("a configuration without dns.domain serves reverse names: %v", r)
		}
	}
}

// compiledOutput is what checkOverlaysCompile compares: the kernel's text (GET /state/linux), the projection of the
// target, the TLS responder's configuration and the NTP server's (rdProjectNTP; nil for a release whose generator did not
// record it), as decoded JSON, with the id of every overlay replaced by its name in the manifest (the release and this
// build give the same overlay another id), also where a name is derived from it.
type compiledOutput struct {
	linux  map[string]string
	target any
	tls    any
	ntp    any
}

func compiledOutputOf(t *testing.T, linux map[string]any, target, tls, ntp []byte, ids map[string]string) compiledOutput {
	t.Helper()
	norm := func(b []byte) []byte {
		for id, name := range ids {
			b = bytes.ReplaceAll(b, []byte(id), []byte("<"+name+">"))
			// the counters of an impairment fault are named after a hash of its key (faultCounterName of the compiler),
			// which holds the overlay's id: an overlay that impairs (the part of a profile) has other counter names
			h := sha256.Sum256([]byte("overlay:" + id + ":impairment"))
			b = bytes.ReplaceAll(b, []byte("fault_"+hex.EncodeToString(h[:5])+"_"), []byte("fault_<"+name+">_"))
		}
		return b
	}
	out := compiledOutput{linux: map[string]string{}}
	for _, k := range []string{"nftables", "tc", "routes", "wireguard"} {
		v, _ := linux[k].(string)
		out.linux[k] = string(norm([]byte(v)))
	}
	// a device keeps the numeral of the identity map from one compile to the next, so the numerals are the order in
	// which a process came to know the devices (the release knew the WireGuard clients from its first revision on, a
	// reopen knows every device at once); which device has which numeral is no behaviour
	out.linux["nftables"] = identityMap.ReplaceAllStringFunc(out.linux["nftables"], func(m string) string {
		return identityNumeral.ReplaceAllString(m, "$1 : <numeral>")
	})
	out.target = decodeAny(t, norm(target))
	out.tls = decodeAny(t, norm(tls))
	if ntp != nil {
		out.ntp = decodeAny(t, norm(ntp))
	}
	return out
}

var (
	identityMap     = regexp.MustCompile(`(?s)map ` + compiler.IdentityMapBase + `_[0-9a-f]+ \{.*?\n  \}`)
	identityNumeral = regexp.MustCompile(`([0-9.]+(?:/[0-9]+)?) : [0-9]+`)
)

// compiledNow is the compiledOutput of this build for the active revision, with the overlays in force.
func compiledNow(t *testing.T, g *gw, s releaseSet, root string, ids map[string]string) compiledOutput {
	t.Helper()
	ctx := context.Background()
	waitRetired(t, g)
	if _, err := g.e.Barrier(ctx); err != nil {
		t.Fatal(err)
	}
	linux := g.do("GET", "/state/linux", nil, nil, nil)
	if linux.Status != 200 {
		t.Fatalf("GET /state/linux: %d %s", linux.Status, linux.Body)
	}
	pv, err := g.e.Preview(ctx, s.m.Revisions.Active)
	if err != nil {
		t.Fatal(err)
	}
	targetJSON, err := json.Marshal(pv.Target)
	if err != nil {
		t.Fatal(err)
	}
	var keaDoc map[string]any
	if pv.Target.Kea != nil {
		if keaDoc, err = pv.Target.Kea.Config.Document(); err != nil {
			t.Fatal(err)
		}
	}
	dns := serviceGet(t, g, filepath.Join(root, s.m.ServiceTokenFile), "/internal/dns/config")
	delete(dns, "generation")
	proj, err := rdProjectTarget(targetJSON, keaDoc, dns)
	if err != nil {
		t.Fatal(err)
	}
	projJSON, _ := json.Marshal(proj)
	tlsCfg := serviceGet(t, g, filepath.Join(root, s.m.ServiceTokenFile), "/internal/tls/config")
	delete(tlsCfg, "generation")
	tlsJSON, _ := json.Marshal(tlsCfg)
	var ntpJSON []byte
	if s.hasExpected("ntp-config.json") {
		ntpJSON, _ = json.Marshal(rdProjectNTP(serviceGet(t, g, filepath.Join(root, s.m.ServiceTokenFile), "/internal/ntp/config")))
	}
	return compiledOutputOf(t, linux.json(t), projJSON, tlsJSON, ntpJSON, ids)
}

// waitRetired waits until the engine has deleted every tc class it keeps standing after a fault id lost its last
// traffic (make-before-break, apply.Retirer: the largest configured delay plus a second of the real clock, which the
// engine of the harness runs on): such a class is what an earlier apply left behind for the packets queued in it, not what
// the configuration compiles to. A transient winner makes one: when the leases of the overlays give Camera_Hall its
// address, its fault cam-stream-lossy (v1.2.0's lab) wins until the overlay of the profile clock-in-2038 on the same
// device overrides it a moment later, and whether its classes were still standing when the kernel was read depended on
// the speed of the machine. The generator of v1.2.0 waits in the same way (rdWaitRetired).
func waitRetired(t *testing.T, g *gw) {
	t.Helper()
	eventuallyTrueDescribed(t, "the retired tc classes are deleted", func() bool { return len(g.e.RetiringTC()) == 0 },
		func() string { return fmt.Sprintf("%+v", g.e.RetiringTC()) })
}

// compiledChange lists what the overlays (and the leases they act on) change in the compiled output: the differences
// from without to with them, as text.
func compiledChange(without, with compiledOutput) []string {
	var diffs []rdDifference
	for _, k := range []string{"nftables", "tc", "routes", "wireguard"} {
		diffs = append(diffs, rdLineDiff(k, without.linux[k], with.linux[k])...)
	}
	diffs = append(diffs, rdJSONDiff("target", "", without.target, with.target)...)
	diffs = append(diffs, rdJSONDiff("tls", "", without.tls, with.tls)...)
	diffs = append(diffs, rdJSONDiff("ntp", "", without.ntp, with.ntp)...)
	out := make([]string, len(diffs))
	for i, d := range diffs {
		out[i] = d.String()
	}
	return out
}

// checkOverlaysCompile: v1.0.0 keeps DNS faults, TLS cases, DHCP actions and profile activations only as overlays (D31),
// v1.1.0 time faults too (M34), which a restart drops, so no upgrade carries one; but the stored profiles and scenarios
// that make them do, and a user makes them again after the update. The test makes the overlays the generator made (the
// stored profile with a DNS and a TLS part on the device that trusts the test CA, a DNS fault, a TLS case, two DHCP
// actions; from v1.1.0 on the profile with a time part and two time faults), with the devices' leases the generator gave
// the harness, and compares what they change in the compiled output with what they changed in the
// release: the change, not the whole output, so that a difference of the active revision itself (upgradeDifferences)
// is not counted twice. The differences must be exactly overlayDifferences[release].
func checkOverlaysCompile(t *testing.T, g *gw, s releaseSet, root string) {
	t.Helper()
	if len(s.m.Overlays) == 0 || len(s.m.OverlayLeases) == 0 {
		t.Fatalf("the release data of %s has no overlays: its generator makes them", s.name)
	}
	oldIDs, ids := map[string]string{}, map[string]string{}
	for _, o := range s.m.Overlays {
		oldIDs[o.ID] = o.Name
	}
	without := compiledNow(t, g, s, root, ids)

	subnets := map[string]int{}
	for sid, n := range g.e.Snapshot().KeaNetworks {
		subnets[n] = sid
	}
	var leases []kea.Lease
	for _, l := range s.m.OverlayLeases {
		if subnets[l.Network] == 0 {
			t.Fatalf("the network %s has no Kea subnet: %v", l.Network, subnets)
		}
		leases = append(leases, kea.Lease{IP: l.IP, MAC: l.MAC, Hostname: l.Hostname, SubnetID: subnets[l.Network], ValidLft: 3600, CLTT: time.Now().Unix()}) // valid by the real clock and by the API's, which is behind it
	}
	g.dhcp.set(leases...)
	g.observe()
	t.Cleanup(func() { g.dhcp.set(); g.observe() })
	for _, o := range s.m.Overlays {
		r := g.do("POST", "/overlays", []byte(o.Body), map[string]string{"Content-Type": "application/json"}, nil)
		if r.Status != 201 {
			t.Fatalf("POST /overlays (%s, as the release took it): %d %s", o.Name, r.Status, r.Body)
		}
		id := r.json(t)["id"].(string)
		ids[id] = o.Name
		t.Cleanup(func() {
			if r := g.do("DELETE", "/overlays/"+id, nil, nil, nil); r.Status != 204 {
				t.Errorf("DELETE /overlays/%s: %d %s", id, r.Status, r.Body)
			}
		})
	}
	if _, err := g.e.Barrier(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, it := range g.do("GET", "/overlays", nil, nil, nil).json(t)["items"].([]any) {
		o := it.(map[string]any)
		if o["state"] != "effective" {
			t.Errorf("the overlay %s is %v, in the release it was effective: %v", ids[o["id"].(string)], o["state"], o)
		}
	}
	with := compiledNow(t, g, s, root, ids)

	var ntpWithout, ntpWith []byte
	if s.hasExpected("ntp-config.json") {
		ntpWithout, ntpWith = s.expected(t, "ntp-config.json"), s.expected(t, "overlays/ntp-config.json")
	}
	oldWithout := compiledOutputOf(t, s.expectedJSON(t, "linux.json").(map[string]any), s.expected(t, "target.json"), s.expected(t, "tls-config.json"), ntpWithout, oldIDs)
	oldWith := compiledOutputOf(t, s.expectedJSON(t, "overlays/linux.json").(map[string]any), s.expected(t, "overlays/target.json"), s.expected(t, "overlays/tls-config.json"), ntpWith, oldIDs)
	count := map[string]int{}
	for _, d := range compiledChange(oldWithout, oldWith) {
		count[d]--
	}
	for _, d := range compiledChange(without, with) {
		count[d]++
	}
	var diffs []rdDifference
	for d, n := range count {
		for ; n < 0; n++ {
			diffs = append(diffs, rdDifference{Kind: "overlays", What: "only the release: " + d})
		}
		for ; n > 0; n-- {
			diffs = append(diffs, rdDifference{Kind: "overlays", What: "only this build: " + d})
		}
	}
	sort.Slice(diffs, func(i, j int) bool { return diffs[i].What < diffs[j].What })
	checkDifferences(t, "overlayDifferences["+s.name+"]", diffs, overlayDifferences[s.name])
}

func keaSubnets(t *testing.T, doc map[string]any) map[string]map[string]any {
	t.Helper()
	raw, _ := json.Marshal(doc)
	var d struct {
		Dhcp4 struct {
			Subnet4 []map[string]any `json:"subnet4"`
		}
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, s := range d.Dhcp4.Subnet4 {
		out[s["subnet"].(string)] = s
	}
	return out
}

// keaOption is the data of the option of that name of a subnet, "" without it.
func keaOption(subnet map[string]any, name string) string {
	opts, _ := subnet["option-data"].([]any)
	for _, o := range opts {
		// a named option by its name, a custom one ("code N", always sent as the gateway sends a custom option) by its code
		if m := o.(map[string]any); m["name"] == name || (m["name"] == nil && m["always-send"] == true && fmt.Sprintf("code %v", m["code"]) == name) {
			s, _ := m["data"].(string)
			return s
		}
	}
	return ""
}

// serviceGet GETs what a service container reads, with the service token the release left in its file: the update
// keeps it, so Kea's hook and the DNS proxy go on working.
func serviceGet(t *testing.T, g *gw, tokenFile, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.au.EnsureServiceToken(tokenFile); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(tokenFile); !bytes.Equal(after, raw) {
		t.Fatal("the service token of the release is not valid any more: the service containers would have to be restarted")
	}
	admin := g.token
	g.token = strings.TrimSpace(string(raw))
	defer func() { g.token = admin }()
	r := g.do("GET", path, nil, nil, nil)
	if r.Status != 200 {
		t.Fatalf("GET %s with the service token: %d %s", path, r.Status, r.Body)
	}
	return r.json(t)
}

func wireGuardPublicKey(t *testing.T, g *gw, s releaseSet, id string) string {
	t.Helper()
	for _, nid := range s.m.Networks {
		nw := g.do("GET", "/networks/"+nid, nil, nil, nil).json(t)
		if nid == id {
			st, _ := nw["status"].(map[string]any)
			pk, _ := st["public_key"].(string)
			return pk
		}
		conf, _ := nw["config"].(map[string]any)
		if clients, ok := conf["clients"].(map[string]any); ok {
			if c, ok := clients[id].(map[string]any); ok {
				key, _ := c["key"].(map[string]any)
				pk, _ := key["public_key"].(string)
				return pk
			}
		}
	}
	return ""
}

// exportOnceClient is a WireGuard client of a hub, by the ids of the hub and the client.
type exportOnceClient struct{ network, id string }

// unexportedExportOnceClients returns the clients of the release's active revision with a generated key and export_once
// that the release never exported (not in export_once_exported): the gateway still holds their private key for the one
// export. The release data of v1.0.0 has none; that of v1.1.0 has rE.
func unexportedExportOnceClients(t *testing.T, s releaseSet) []exportOnceClient {
	t.Helper()
	exported := map[string]bool{}
	for _, id := range s.m.ExportOnceExported {
		exported[id] = true
	}
	rev, _ := s.expectedJSON(t, "revisions/"+itoa(s.m.Revisions.Active)+".json").(map[string]any)
	cfg, _ := rev["configuration"].(map[string]any)
	networks, _ := cfg["networks"].(map[string]any)
	var out []exportOnceClient
	for nid, n := range networks {
		clients, _ := n.(map[string]any)["clients"].(map[string]any)
		for id, c := range clients {
			key, _ := c.(map[string]any)["key"].(map[string]any)
			if key["mode"] == "generated" && key["export_once"] == true && !exported[id] {
				out = append(out, exportOnceClient{network: nid, id: id})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// storedPrivateKey returns the private key the store holds for a WireGuard client or link, or "" when it holds none.
func storedPrivateKey(t *testing.T, root, id string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "secrets", "wireguard", id+".json"))
	if err != nil {
		t.Errorf("the WireGuard secrets of %s: %v", id, err)
		return ""
	}
	var sec struct {
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal(raw, &sec); err != nil {
		t.Errorf("the WireGuard secrets of %s: %v", id, err)
	}
	return sec.PrivateKey
}

// auditServed returns every entry GET /audit serves, page by page.
func auditServed(t *testing.T, g *gw) []map[string]any {
	t.Helper()
	var served []map[string]any
	cursor := ""
	for page := 0; page < 100; page++ {
		path := "/audit?limit=100"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		r := g.do("GET", path, nil, nil, nil)
		if r.Status != 200 {
			t.Fatalf("GET %s: %d %s", path, r.Status, r.Body)
		}
		p := r.json(t)
		for _, it := range p["items"].([]any) {
			served = append(served, it.(map[string]any))
		}
		next, _ := p["next_cursor"].(string)
		if next == "" {
			break
		}
		cursor = next
	}
	return served
}

// checkAuditKept: every line the release wrote is served, unchanged (checkAuditContinues checks that what this build
// writes comes after it).
func checkAuditKept(t *testing.T, g *gw, s releaseSet) {
	t.Helper()
	served := auditServed(t, g)
	byID := map[string]map[string]any{}
	for _, e := range served {
		byID[e["id"].(string)] = e
	}
	lines := strings.Split(strings.TrimSpace(string(s.expectedData(t, "audit/audit.jsonl"))), "\n")
	last, _ := strconv.Atoi(s.m.AuditLastID)
	if len(lines) != last {
		t.Errorf("the release wrote %d lines, its last id is %d", len(lines), last)
	}
	for _, l := range lines {
		var want map[string]any
		if err := json.Unmarshal([]byte(l), &want); err != nil {
			t.Fatal(err)
		}
		got, ok := byID[want["id"].(string)]
		if !ok {
			t.Errorf("the audit entry %s (%s) of the release is gone", want["id"], want["action"])
			continue
		}
		for _, d := range rdJSONDiff("audit "+want["id"].(string), "", want, any(got)) {
			t.Errorf("an audit entry of the release is served differently: %s", d)
		}
	}
	for id := range byID {
		if n, err := strconv.Atoi(id); err != nil || n < 1 {
			t.Errorf("an audit entry with the id %q", id)
		}
	}
}

// The retention of the audit log a release's active revision sets (settings.retention.audit, which v1.2.0 applies) applies
// after the update too: with the audit log's clock a day before it runs out every line of the release is kept, a day after
// it none is (the default, a year, would keep them).
func TestTheRetentionOfTheAuditLogThatAReleaseSetsApplies(t *testing.T) {
	for _, s := range releaseSets(t) {
		rev, _ := s.expectedJSON(t, "revisions/"+itoa(s.m.Revisions.Active)+".json").(map[string]any)
		cfg, _ := rev["configuration"].(map[string]any)
		settings, _ := cfg["settings"].(map[string]any)
		retention, _ := settings["retention"].(map[string]any)
		audit, _ := retention["audit"].(string)
		if audit == "" {
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			keep, err := time.ParseDuration(audit)
			if err != nil {
				t.Fatalf("settings.retention.audit %q of the release: %v", audit, err)
			}
			last, _ := strconv.Atoi(s.m.AuditLastID)
			// the release's lines are told by their time, before the API clock of the generator ended (with the real clock
			// of its audit log, a minute or so): what this build writes has the time of the reopen's audit clock, and once
			// every line is gone the log may hand out their ids again
			before := s.m.APIClock.End.Add(time.Hour)
			releaseLines := func(g *gw) int {
				n := 0
				for _, e := range auditServed(t, g) {
					if at, err := time.Parse(time.RFC3339Nano, e["time"].(string)); err == nil && at.Before(before) {
						n++
					}
				}
				return n
			}
			g, _, _ := openReleaseSetWith(t, s, clock.NewFake(s.m.GeneratedAt.Add(keep-24*time.Hour)))
			if n := releaseLines(g); n != last {
				t.Errorf("a day before the retention of %s runs out %d of the release's %d audit lines are served", audit, n, last)
			}
			g, _, _ = openReleaseSetWith(t, s, clock.NewFake(s.m.GeneratedAt.Add(keep+24*time.Hour)))
			// the retention applies with the revision, which the start applies
			eventuallyTrue(t, "the release's audit lines past the retention are dropped", func() bool { return releaseLines(g) == 0 })
		})
	}
}

// checkAuditContinues: what this build wrote to the release's audit log (the tokens' revisions and their discards, the
// logins) has ids above the release's last one, each once. A counter that started again at 1 would give entries the
// ids of the release's, and the paging of GET /audit and the lookup by id would return either.
func checkAuditContinues(t *testing.T, g *gw, s releaseSet) {
	t.Helper()
	last, err := strconv.Atoi(s.m.AuditLastID)
	if err != nil {
		t.Fatalf("audit_last_id %q", s.m.AuditLastID)
	}
	seen := map[int]bool{}
	old, written := 0, map[string]int{}
	for _, e := range auditServed(t, g) {
		n, err := strconv.Atoi(e["id"].(string))
		if err != nil || n < 1 {
			t.Errorf("an audit entry with the id %q", e["id"])
			continue
		}
		if seen[n] {
			t.Errorf("two audit entries have the id %d", n)
		}
		seen[n] = true
		if n <= last {
			old++
			continue
		}
		action, _ := e["action"].(string)
		written[action]++
	}
	if old != last {
		t.Errorf("%d audit entries have an id up to the release's last (%d): the release wrote %d", old, last, last)
	}
	// what checkTokens and the logins did; the exact names are the API's (auth.login, revision.create)
	for _, action := range []string{"revision.create", "revision.discard", "auth.login"} {
		if written[action] == 0 {
			t.Errorf("no %s written by this build has an id above the release's last (%d): %v", action, last, written)
		}
	}
}

// checkTokens: every token of the release authenticates with its scope and only that; the revoked one does not; the
// expiring one keeps its expiry; and ids of revisions are never handed out twice.
func checkTokens(t *testing.T, g *gw, s releaseSet) {
	t.Helper()
	listed := map[string]map[string]any{}
	g.token = s.token(t, "rd-full")
	for _, it := range g.do("GET", "/auth/tokens", nil, nil, nil).json(t)["items"].([]any) {
		m := it.(map[string]any)
		listed[m["id"].(string)] = m
	}
	scopes := map[string]bool{}
	for _, tk := range s.m.Tokens {
		g.token = tk.Value
		r := g.do("GET", "/auth/session", nil, nil, nil)
		if tk.Revoked {
			if r.Status != 401 {
				t.Errorf("the revoked token %s authenticates: %d", tk.Name, r.Status)
			}
			if _, ok := listed[tk.ID]; ok {
				t.Errorf("the revoked token %s is listed", tk.Name)
			}
			continue
		}
		if r.Status != 200 || r.json(t)["scope"] != tk.Scope {
			t.Errorf("the token %s (%s) does not authenticate with its scope: %d %s", tk.Name, tk.Scope, r.Status, r.Body)
			continue
		}
		scopes[tk.Scope] = true
		l, ok := listed[tk.ID]
		if !ok || l["name"] != tk.Name {
			t.Errorf("the token %s is not listed as it was: %v", tk.Name, l)
		}
		if tk.ExpiresAt != "" {
			want, _ := time.Parse(time.RFC3339Nano, tk.ExpiresAt)
			got, _ := time.Parse(time.RFC3339Nano, l["expires_at"].(string))
			if !got.Equal(want) {
				t.Errorf("the token %s expires at %v, it expired at %s", tk.Name, l["expires_at"], tk.ExpiresAt)
			}
		}
		// what the scope allows: read creates nothing, overlays may create an overlay but no revision, full a revision
		create := map[string]string{"Content-Type": "application/merge-patch+json", "If-Match": `"` + itoa(g.activeID()) + `"`}
		patch := map[string]any{"uplink": map[string]any{"gateway": "203.0.113.12"}}
		switch tk.Scope {
		case "read", "overlays":
			if r := g.do("POST", "/revisions", patch, create, nil); r.Status != 403 {
				t.Errorf("the %s token %s creates a revision: %d %s", tk.Scope, tk.Name, r.Status, r.Body)
			}
			g.badRequest = true // an empty overlay: whether the scope lets it through to the validation is the point
			o := g.do("POST", "/overlays", map[string]any{}, nil, nil)
			g.badRequest = false
			if (tk.Scope == "read") != (o.Status == 403) {
				t.Errorf("the %s token %s: POST /overlays answers %d", tk.Scope, tk.Name, o.Status)
			}
		case "full":
			r := g.do("POST", "/revisions", patch, create, nil)
			if r.Status != 201 {
				t.Errorf("the full token %s creates no revision: %d %s", tk.Name, r.Status, r.Body)
				continue
			}
			// the store's ids are never handed out twice, not those of discarded revisions either
			id := int64(r.json(t)["id"].(float64))
			if id < s.m.Revisions.NextID {
				t.Errorf("the new revision got the id %d, the release had handed out ids below %d", id, s.m.Revisions.NextID)
			}
			if d := g.do("DELETE", "/revisions/"+itoa(id), nil, nil, nil); d.Status != 204 {
				t.Errorf("discarding %d: %d", id, d.Status)
			}
		}
	}
	for _, sc := range []string{"read", "overlays", "full"} {
		if !scopes[sc] {
			t.Errorf("the release data has no live token of the scope %s", sc)
		}
	}
	// the service token, which the service containers read from their file
	raw, err := os.ReadFile(filepath.Join(g.root, s.m.ServiceTokenFile))
	if err != nil {
		t.Fatal(err)
	}
	g.token = strings.TrimSpace(string(raw))
	if r := g.do("GET", "/internal/dns/config", nil, nil, nil); r.Status != 200 {
		t.Errorf("the service token of the release: %d", r.Status)
	}
	g.token = s.token(t, "rd-full")
}

// An entry of the expected differences covers exactly as many differences as it names, on the interfaces it names: a
// regression that looks like an accepted change (the NTP redirect on one interface more, or on the management
// interface; a second set in the nft table) is reported, not absorbed by the entry.
func TestAnExpectedDifferenceCoversOnlyTheDifferencesItNames(t *testing.T) {
	ntp, setEnd := upgradeDifferences["v1.0.0"][0], upgradeDifferences["v1.0.0"][12]
	if setEnd.Pattern != "nftables: +   }" {
		t.Fatalf("the entry of the end of the set is %q", setEnd.Pattern)
	}
	dnat := func(iface, addr string) rdDifference {
		return rdDifference{"nftables", fmt.Sprintf("+     iifname %q ip saddr %s.0/24 ip daddr %s.1 udp dport 123 dnat to 169.254.100.2:123", iface, addr, addr)}
	}
	// the entry counts the ends of the chains of M35b too; here it stands for the end of the set alone
	setEnd.Count = 1
	want := []expectedDifference{{ntp.Pattern, 2, ntp.Reason, ntp.Issue, ntp.Notes}, setEnd}
	accepted := []rdDifference{dnat("br-iot", "10.10.0"), dnat("br-bench", "10.20.0"), {"nftables", "+   }"}}
	if p := differenceProblems("test", accepted, want); len(p) != 0 {
		t.Fatalf("the accepted differences are reported: %v", p)
	}
	for name, more := range map[string]rdDifference{
		"the redirect on one interface more":       dnat("br-iot", "10.30.0"),
		"the redirect on the management interface": dnat("mgmt0", "192.168.56"),
		"the redirect on the uplink":               dnat("wan0", "203.0.113"),
		"a second block in the table":              {"nftables", "+   }"},
	} {
		if p := differenceProblems("test", append(append([]rdDifference(nil), accepted...), more), want); len(p) != 1 {
			t.Errorf("%s: %d problems, want 1: %v", name, len(p), p)
		}
	}
	if p := differenceProblems("test", accepted[1:], want); len(p) != 1 || !strings.Contains(p[0], "matches 1") {
		t.Errorf("a redirect that is gone: %v", p)
	}
	if p := differenceProblems("test", accepted, []expectedDifference{{Pattern: setEnd.Pattern}}); len(p) != 2 {
		t.Errorf("an entry without its count: %v", p)
	}
}

// The order of the rules in an nft chain is behaviour, and the comparison of the compiled output sees it: the access
// rules of the v1.0.0 lab are an allow for esp32-42 before a reject for the rest of IoT, and the same lines with the
// reject first are a difference, which the comparison of the lines as a multiset does not report.
func TestTheOrderOfTheRulesInAChainIsComparedWithTheRelease(t *testing.T) {
	var s releaseSet
	for _, set := range releaseSets(t) {
		if set.name == "v1.0.0" {
			s = set
		}
	}
	old, _ := s.expectedJSON(t, "linux.json").(map[string]any)["nftables"].(string)
	rules := rdChains(old)["access_forward"]
	if len(rules) != 4 || !strings.HasSuffix(rules[0], " accept") || !strings.Contains(rules[2], " reject ") {
		t.Fatalf("the access rules of the v1.0.0 lab are not an allow before a reject:\n%s", strings.Join(rules, "\n"))
	}
	if d := rdChainOrderDiff("nftables", old, old); len(d) != 0 {
		t.Fatalf("the same text: %v", d)
	}
	swapped := strings.Replace(old, rules[0], "SWAP", 1)
	swapped = strings.Replace(swapped, rules[2], rules[0], 1)
	swapped = strings.Replace(swapped, "SWAP", rules[2], 1)
	if d := rdLineDiff("nftables", old, swapped); len(d) != 0 {
		t.Fatalf("the swap changed the lines: %v", d)
	}
	d := rdChainOrderDiff("nftables", old, swapped)
	if len(d) != 1 || !strings.HasPrefix(d[0].What, "chain access_forward: rule 1 ") {
		t.Errorf("the reject before the allow: %v", d)
	}
	// a rule one side has more is no change of the order of the others
	more := strings.Replace(old, "    jump access_forward\n", "    jump access_forward\n    udp dport 123 accept\n", 1)
	if d := rdChainOrderDiff("nftables", old, more); len(d) != 0 {
		t.Errorf("a rule more: %v", d)
	}
}

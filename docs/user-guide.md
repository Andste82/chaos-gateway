# User guide

How to use Chaos Gateway day to day: what it is, how the web app is laid out, and how to do the things you bought it for. The
installation is [install.md](install.md); automation is the [API guide](api-guide.md) and the [cookbook](cookbook.md); when something
does not work see [troubleshooting](troubleshooting.md) and [recovery](recovery.md). What release v1.0.0 can and cannot do is in its
[release notes](release-notes/v1.0.0.md); this guide also describes what was added after it (the NTP server and time faults, device
names and DNS domains, device presence by ARP, the API tokens page, the WireGuard client export and rename).

## Contents

- [What it is](#what-it-is)
- [The ideas to know](#the-ideas-to-know)
- [The web app](#the-web-app)
- [Devices](#devices)
- [Faults and profiles](#faults-and-profiles)
- [Access rules](#access-rules)
- [DNS faults](#dns-faults)
- [Device names and domains](#device-names-and-domains)
- [Time faults and the NTP server](#time-faults-and-the-ntp-server)
- [TLS cases and interception](#tls-cases-and-interception)
- [DHCP actions](#dhcp-actions)
- [Scenarios and runs](#scenarios-and-runs)
- [Captures](#captures)
- [Diagnostics and probes](#diagnostics-and-probes)
- [Networks, WireGuard and port forwarding](#networks-wireguard-and-port-forwarding)
- [Changing the configuration](#changing-the-configuration)
- [API tokens](#api-tokens)
- [Activity: who changed what](#activity-who-changed-what)
- [From a test: chaosctl](#from-a-test-chaosctl)
- [Security](#security)
- [What it does not do](#what-it-does-not-do)

## What it is

Chaos Gateway is a Linux machine that sits as the **gateway** between a test network with devices under test (IoT devices, mostly) and
the upstream network. Everything the devices send passes through it, so it can slow it, break it, answer it wrongly, record it and
measure it, per device, per kind of traffic, in both directions, from a web app or a script. It also does what a gateway does for
them (routing, NAT, DHCP, DNS); that is the foundation, not the point.

```text
Test automation (REST, chaosctl)        Browser (web app)
              \                              /
Devices under test --> [ Chaos Gateway ] --> upstream network, servers
  (test network)        routing, DHCP, DNS
                        firewall, faults, TLS cases, capture
```

You describe **what should happen** to traffic ("the device's upload gets 200 ms more latency", "the broker's name does not resolve",
"the broker's certificate has expired"); the gateway works out how Linux does it, applies it, checks in the kernel that it is in force,
and removes it again when the time is up. A test that crashes does not leave the network broken.

## The ideas to know

| Idea | Meaning |
|---|---|
| **Network** | a test network: a subnet with the gateway's address on a bridge, DHCP and DNS, the physical ports attached to it. Also WireGuard networks and the management and uplink networks, which the operating system keeps |
| **Device** | a device under test, recognised by MAC, IP address or WireGuard peer. *Configured* (you described it) or *discovered* (the gateway saw it) |
| **Group** | a named set of devices |
| **Fault** | a way to impair traffic that matches a selector (who, to where, which protocol and ports, which direction). A fault belongs to one *family*: impairment (latency, jitter, loss, rate, reorder, duplicate, corrupt, blackout, flapping), MTU, DNS, TLS, DHCP, time (the NTP server) or tunnel |
| **Profile** | a named bundle of fault parameters ("Bad LTE"), built in or your own |
| **Access rule** | allow, drop, reject or TCP reset for traffic that matches a selector; an ordered list, first match wins |
| **Overlay** | a change that lives at run time: a fault, profile activation, rule, DNS fault, TLS case, time fault or DHCP action with an owner and an expiry. Never part of the configuration; gone at a restart |
| **Configuration and revision** | what is saved: networks, devices, rules, persistent faults, profiles, scenarios. Every change is a new immutable *revision*, previewed and then applied; you can go back |
| **Scenario and run** | a timeline of steps (a fault at 10 s, a rule at 30 s, restore at 45 s) with checks; a *run* is one execution with a report |
| **Probe** | a virtual client inside the gateway that gets an address by DHCP and meets the same faults as a device; for measuring and for testing before the hardware is connected |

**Overlays win over the configuration.** For each fault family the gateway first looks at the overlays, and only if none matches at the
configuration; within a layer the most specific target wins (device, then group, then network, then everything) and, at equal
specificity, the newer fault. Parameters are never merged: the winning fault's complete set applies. Faults of different families add
up (a DNS fault and a latency fault on one device both apply). Access rules are judged before faults: a dropped packet meets no fault.
The **Explain** feature shows the result for any traffic.

A fault applies to the connections a device **initiates**, in both directions (upload is the direction the connection was opened in,
download the replies). Latency values are one way, per direction. A rate limit is per device: "2 Mbit/s" on a network gives every device
its own 2 Mbit/s.

## The web app

Open `https://<management address>:8443`. After the [first setup](install.md#4-finish-the-setup) you log in with the admin password.
The navigation on the left: **Overview**, **Devices**, **Flows**, **Networks**, **Access rules**, **Faults**, **Profiles**, **Scenarios**,
**Captures**, **Interception**, **Diagnostics**, and at the bottom **API tokens** and **Log out**. Every page has a header with the revision and whether there are changes not applied yet,
the health of the gateway, the number of active faults and a **`</> API`** button: it shows the request that does what the open dialog
or the last action does, as HTTP or as `curl`. Everything you can do in the web app you can do from a test the same way.

- **Overview**: the topology (test networks, gateway, uplink) with a badge on the path that has a fault, the active faults with target,
  effect, packets affected and the time left, a running scenario with its progress, the uplink traffic and recent events.
- **A red banner across the page** means the gateway is in **safe mode** (it could not apply its configuration; only management access
  works): the banner says why and links to the [recovery instructions](recovery.md#safe-mode). A grey banner means the web app has
  lost the gateway; the data shown is then greyed out with the time of the last update.
- A countdown banner means a change is waiting for your confirmation ([below](#changing-the-configuration)).

## Devices

The **Devices** screen lists every device with its name, address, MAC, network, traffic, faults and state, with a search and filters
(all, online, with faults, not adopted, adopted). A device that the gateway saw but you did not describe is *discovered* and listed under
the host name of its DHCP lease. **Adopt** it to make it a configured device, optionally keeping the address of its current lease as a
fixed address (a DHCP reservation). **Edit** changes a configured device (name, identifiers, network, fixed IP, whether it trusts the
gateway's test CA, labels); **Remove** takes it out of the configuration and lists what refers to it (rules, faults, groups, port
forwards, scenarios), which go with it in the same change. MAC and traffic are listed only in a window wide enough for all the
columns (about 1480 px); a narrower one leaves them out, so the list fits a laptop screen, and the device page has both.

A device is **online** while it gives signs of life: its traffic, a DHCP lease or renewal, a confirmed entry in the gateway's ARP table,
for a WireGuard client a recent handshake. A device that has been quiet for the **probe interval** of its network (45 s by default,
*Device presence* in the network's settings) gets one ARP request from the gateway: a device that is there answers it, even when it
sends nothing else, and stays online; one that does not answer is offline a few seconds later. A device that talks on its own is never
asked. A probe interval of `0s` turns the requests off; a device is then offline 60 s after its last sign of life. A device the
gateway cannot ask (one behind a router in the network) is offline after the probe interval and 30 s more, but not before 60 s (75 s
with the default interval). A device whose network adapter sleeps and does not answer ARP (some phones on
WiFi) is better served by a longer interval.

The device page shows the identity, the faults in force with their parameters, the packets they affected and the time left, the path
from the device through the gateway to one of its destinations (blue as configured, orange where a fault wins, red where a rule drops),
the device's newest connections, its ten newest DNS queries (an answer that a DNS fault changed in orange), its DHCP lease and DHCP
actions, the **Time** panel (below), its captures and the port forwards to it, with the buttons **Add fault** (every kind: impairment,
DNS, TLS, time, …), **Apply profile**, **Diagnose** and **Capture**.
It also shows the device's **DNS name** (`kamera-flur-1.lab.internal → 10.10.0.11`, or why it has none) with an **Edit** button: a
configured device is reachable by name in the domain of its network ([Device names and domains](#device-names-and-domains)). While a
change not applied yet gives the device another name (a DNS name, a rename that derives another one, a move to another network), the
row marks the name it will have. The device list's search finds a device by that name too.

## Faults and profiles

**Faults** shows the faults grouped by family and sorted by target (device, group, network, any, global), those from the configuration
and those from overlays marked, with the packets each affected, the time left and "overridden by X" where another fault wins.
**Add fault** opens the dialog:

1. the **kind** (impairment, MTU/PMTUD, tunnel, DNS, TLS, Time (NTP));
2. the **target**: a device, group, network or everything (a tunnel fault: a WireGuard client or link);
3. the **traffic**: all of it, or a destination (address, prefix, host name, network), protocol and ports;
4. the **direction**: both (the same in each) or upload and download each with its own values;
5. the **values**: start from a preset (LTE, Bad LTE, Satellite, Offline) and adjust latency, jitter, loss and the duration; *Advanced*
   has rate, queue limit, reorder, duplicate, corrupt, keep packet order, delay distribution, burst loss, loss correlation and flapping;
6. **Save as**: an *overlay* (applies now and goes with its duration or at the next restart) or *Configuration* (a persistent fault in
   the next revision). Test faults are overlays.

The preview sentence under the form says what it will do ("ESP32-42 upload: +200 ms ± 50 ms"). A DNS fault, a TLS case and a time fault are always
overlays. A fault that matched no packet shows 0 affected packets: that is how you notice that it never hit the traffic you meant.

**Profiles** has a card per profile (built in: Normal, LTE, Bad LTE, Satellite, Congested WiFi, Offline, Intermittent, DNS broken, TLS
broken, and the eight time presets) with its parameters and where it is active. Activate one on a scope with a duration, or make your own (name, description,
impairment and MTU parts; through the API a profile can also carry a DNS, TLS or time part, which the profile editor keeps but does not edit).
The names of the built-in profiles are reserved. One profile can be active per scope, so activating a profile replaces the one that is active there (a time
preset on a device replaces an LTE profile of that device: for both, add a time fault of its own next to the profile, see *Time faults* below).
A profile with a time part is activated on a device, a group or a network only: on *Everything* or a remote network the activation is refused. **Measure with probe** on a card checks on a
probe that the link really behaves like the profile says ([Diagnostics and probes](#diagnostics-and-probes)). The built-in values are
starting points, not measurements of a particular network.

Two things to know about the faults: *jitter reorders packets* (netem does; *keep packet order* trades that for a changed delay
distribution), and *loss of a locally generated reply* is not what a device would see from a distant server, which is why services on the
gateway (DNS, the TLS responder) run behind the same path as forwarded traffic.

## Access rules

**Access rules** is the ordered list of rules: position, name, who, to where, action (Allow, Drop, Reject, TCP reset), how many packets
hit it and an enable switch. The first matching rule wins; overlay rules (from tests) are shown above the configured ones. **Control
plane access** is locked at the top: the management network can always reach the UI, API and SSH. The editor has *IF* (from, to,
protocol, ports) and *THEN*, and a box that says how many packets matched and what the rule does in words. *Also cut existing
connections* resets the connections that are open, as a real outage would; without it a new rule applies to new connections only.

Reject answers with an ICMP error of your choice (port unreachable by default). Whether networks may talk to each other is the **access
matrix**, set per pair of networks; a rule with *Allow* is an exception to it. Rules with a host name apply to the addresses the gateway's
DNS proxy handed out for that name: best effort, not for a device with a hardcoded address or DNS over HTTPS.

## DNS faults

The gateway's DNS proxy answers the test networks, so the web app can make it fail: **Add fault**, kind DNS. Choose an action (NXDOMAIN,
SERVFAIL, no answer, delayed answer, wrong answer, truncated answer, short TTL), the host names (exact or `*.suffix`, empty is every name)
and the target. The DNS log of a device (the device page) shows what it asked. The device has to use the gateway's DNS (DHCP gives it
out); *redirect hardcoded DNS* on a network sends queries to other resolvers to the proxy too.

## Device names and domains

A network can have a **DNS domain** (*DNS domain* in the network's settings, `dns.domain`), for example `lab.internal`. The gateway's
DNS proxy then answers for that domain itself, and every configured device of the network is reachable as `<name>.<domain>`: an adopted
device `Kamera_Flur_1` in `lab.internal` is `kamera-flur-1.lab.internal`, from a client of any test network and of any WireGuard
network. The gateway itself is `gw.<domain>`, at its address in that network. A network without a domain has no names, as before.

**Which domain.** Use a name that cannot exist on the Internet: `.internal` (reserved for private use by ICANN in 2024), `home.arpa`
(RFC 8375) or `.test` (RFC 6761), for example `iot.internal`, `lab.home.arpa`, `lab.test`. The network dialog proposes
`<network name>.internal`. The gateway answers **every** name under its domain itself: a name without an entry gets NXDOMAIN and is
never asked upstream (so internal names do not leak). Any other domain is accepted with a warning, because real names under it stop
working for the test networks: with `lab.example.com` the devices can no longer resolve real hosts under it, and a single label such as
`lan` or `home` makes the gateway answer the whole top-level domain (warning `domain_is_top_level`); an invented top-level domain like
`.testbed` may become a real one later (`domain_not_private`). Refused are `.local` and names under it (mDNS: many devices never ask a DNS
server for them), `localhost`, `invalid`, `onion`, `alt`, `arpa` (except `home.arpa`), a last label of digits only (`10.10`), the same
domain on two networks, and a domain under another network's domain.

**The name of a device** is its *DNS name* (`dns_name`, in the device dialog) when you set one: one label of `a-z`, `0-9` and `-`, at
most 63 characters. Without it the name is derived from the device's name: lower case, every other character becomes `-`, repeated and
leading or trailing `-` are dropped (`ESP32_Küche` → `esp32-k-che`, `Kamera_Flur_1` → `kamera-flur-1`). The dialog shows the derived
name as the placeholder and says where the device will be reachable. Two devices of one domain with the same name are refused, and so is
`gw`; set a DNS name for one of them. The network dialog checks this too when you give a network a domain: a domain that would give
two of its devices the same name, or one of them `gw`, is refused under the domain field. A WireGuard client is named after its name in its hub's domain (`rc.vpn.internal`) and has no
DNS name of its own: a client whose name gives a name another client or device has there (`rA_` and `rA` are both `ra`), or `gw`, is
refused, and the *Add client* and *Rename* dialogs say so under the name; rename the client (*Rename* in its row), or set a DNS name on the device. Probes and
discovered devices have no name. A device without a network is named in the domain of the network it is seen in; a name collision
there is not refused, only warned about in the preview (`dns_name_taken`), so set the device's network to have its name checked.

**The address** the name gives is:

- the device's **fixed IP**, when it lies in the network. A new reservation reaches the device only at its next DHCP renewal, so until
  then the name gives the reserved address while the device still answers on its old one;
- otherwise the address the gateway sees for the device now, inside the network: its current DHCP lease first (a device that set an
  address by hand while it still holds a lease resolves to the lease until it ends), then its neighbor entries. When the device gets
  another address, the name follows at the next observation (about a second), without applying anything;
- nothing while the device has no address in its network (it is unplugged, not seen yet, or seen only in another network): the name is
  then NXDOMAIN, and the device page says why.

The **network** whose domain applies is the device's configured network; a device without one is named in the network of its most
current address (a device that moves to another network is named there as soon as the gateway sees it there). The network includes the
networks behind its routers (*Routes*, a hub's client networks, a link's routes): a device behind a router in the network is named in its
domain too. Adopting a device always sets its network. For a device without a network the gateway cannot check a name collision in
advance (it depends on where the device shows up), so the preview only warns (`dns_name_taken`, also for a device the revision adds,
placed where its MAC address is seen now) and the device that was configured with a network, then the one with the lower ID, keeps the
name.

**How the gateway answers** the names of its domains:

- A record: the address, with a TTL of 60 s, so a client that cached the name picks up a new address within a minute;
- any other type of a known name (AAAA, HTTPS, MX, …): an empty answer (NOERROR without records, "NODATA"), not NXDOMAIN, because the
  test networks are IPv4 only and NXDOMAIN would make some clients give up the name entirely;
- a name without an entry: NXDOMAIN, with the zone's SOA, so clients cache the negative answer for 30 s only;
- the reverse lookup (PTR, `dig -x 10.10.0.11`) of a device's address and of the gateway's address gives the name, so logs and
  `traceroute` show it; the reverse lookup of other addresses goes upstream as before.

**Static entries** (*DNS* in the network's settings, also on WireGuard networks) win over a device with the same name: the preview warns
(`static_entry_shadows_device`, for a device without a network too when it is seen in that domain) and the device page says "a static
DNS entry with this name answers instead" (status `shadowed` in the API and in `chaosctl device show`). A static entry under a domain is answered for the clients of every
network, like the device names; a static entry outside every domain stays the network's own.

**The short name.** The domain is also the DHCP search domain of the network (option 15; a network without a domain sends none), unless you set *Search domain (option 15)* to
something else (the preview warns when the two differ; the gateway answers only the DNS domain) or tick *Send no search domain*
(`dhcp.options.domain: ""`). A client that uses the search domain
resolves `kamera-flur-1` alone. The devices have to ask the gateway's DNS: when the network's DHCP hands out other DNS servers, the
preview warns (`dns_domain_bypassed`) unless *redirect hardcoded DNS* is on.

**WireGuard.** A hub with a domain puts it into the exported configuration of a client that uses the gateway's DNS (*DNS: gateway*,
the default of the client dialog): `DNS = 10.99.0.1, vpn.internal`, which wg-quick and the WireGuard apps take as the search domain. A
client with its own DNS servers gets only those, and *none* gets no DNS line. A client of a hub without a domain keeps the export it had.

**Faults.** The DNS faults apply to these names like to any other: an NXDOMAIN fault on `kamera-flur-1.lab.internal` breaks the name
for the devices of the fault's target, and a wrong answer points it elsewhere. The DNS log shows the queries.

The answers are not signed: a client that validates DNSSEC itself needs a negative trust anchor for the domain (most devices do not
validate). [Troubleshooting](troubleshooting.md#symptoms) (*A device name does not resolve*) helps when a name does not resolve.

From a test, `chaosctl device show` prints a device's name and its address, and `chaosctl device set --dns-name` sets it (the scope
*full*). Here the network IoT gets the domain `iot.internal`, and the device esp32-42 is reachable as `esp32-42.iot.internal`:

```sh run
adm="Authorization: Bearer $CHAOSGW_ADMIN_TOKEN"
api="$CHAOSGW_URL/api/v1"
iot=$(curl -sS -H "$adm" "$api/networks/IoT" | jq -r .id)
active=$(curl -sS -H "$adm" "$api/revisions/active" | jq -r .id)
candidate=$(jq -n --arg iot "$iot" '{networks: {($iot): {dns: {domain: "iot.internal"}}}}' |
  curl -sS -H "$adm" -H "Content-Type: application/merge-patch+json" -H "If-Match: \"$active\"" -d @- "$api/revisions" | jq -r .id)
curl -sS -H "$adm" -X POST "$api/revisions/$candidate/apply" | jq -r .status
chaosctl device show esp32-42 | grep '^dns'
```

```text output
active
dns label:  esp32-42 (derived from the name)
dns:        esp32-42.iot.internal -> 10.10.0.31
```

## Time faults and the NTP server

Wrong time is a frequent cause of failures in IoT devices: a certificate that is "not yet valid" after a reset to 1970, a token that
expires at once, the 2038 overflow. Devices take their time from NTP, and NTP is not authenticated, so the gateway runs its **own NTP
server** (`chaosgw ntp`, in the service namespace like the DNS proxy) and answers instead of the real one. It never forwards a query.

**Normal operation.** The server serves the clock of the gateway's host: stratum 2, leap indicator 0, receive time from the kernel's
time stamp of the packet. While the host clock is not synchronized (the preflight check `host.clock` warns, and the health component
`ntp` says so) the server honestly answers stratum 16 with leap indicator 3, which a correct client ignores (a fault with an absolute
time does not use the host clock and is served as it is; the invalid answers, which carry a time too, claim no synchronization either while the host clock is wrong): start `chrony` or
`systemd-timesyncd` on the host. A test network has the time service on by default, and DHCP hands out the gateway's address as the
NTP server (option 42) unless the network names other servers, its time service is off, or the gateway has no service namespace (the health component `ntp`
says `disabled`). Control and private modes (6 and 7) get no answer, no reply is larger
than its query, and a device that asks more than 16 times a second is not answered beyond that. The server answers only sources inside the
address range of a test network (the networks behind its routers and the routes of WireGuard peers included): a datagram with another source address
gets no answer and no entry in the log. A WireGuard client gets no DHCP, and the group *Time (NTP)* of the network edit form exists for LAN networks only: point the
client at the gateway's tunnel address, or activate a time fault for it, which redirects its UDP 123 traffic to the server.

**Hardcoded servers.** Most firmware has its NTP server compiled in. A network setting **Redirect NTP to other servers to the gateway's
NTP server** (Networks, Edit, group *Time (NTP)*) sends such queries to the gateway's server, and the reply leaves with the address
and port of the server the device asked. A time fault redirects the NTP traffic of its target by itself, whether or not the network
setting is on, because a fault that silently misses the device would let a test pass that should fail. Where the redirect cannot work
(the service namespace is gone) the traffic fails closed: the real server is not reached.

**A server inside the device's own network is out of reach.** The gateway redirects the queries that pass through it. A query to a server in the
same segment as the device (the network and the networks behind its routers: a lab NTP server at 10.10.0.5 for a device in 10.10.0.0/24) is
switched or routed directly and never meets the redirect, as with the hardcoded DNS redirect. A time fault for that server, or a time fault for every server
of a device that gets such a server from DHCP, does not change what the device sees; the fault still shows as in force. The preview warns
(`ntp_server_inside`) when a fault names a destination inside the network's segments or applies to a network whose DHCP hands out an NTP server inside them,
and `explain` reports no time fault for such a destination. Put the lab server in another network, or point the device at the gateway. The gateway's own address of the
network is not affected: it is served, with the fault.

**Time faults.** **Add fault**, kind *Time (NTP)*, target a device, group or network (not *Everything*, not a remote network).
Choose what the server answers:

| Answer | What the server does | What it tests |
|---|---|---|
| a time of your choice | the correct time plus an **offset** (`+400d`, `-90s`, `-1y2d`; a year has 365 days), or an **absolute** instant that runs on from the moment the fault starts; on top of it a **drift** in ppm (1000 ppm adds 10 ms in 10 s) and a **leap** indicator (insert or delete) | certificates "not yet valid" or expired, tokens, schedules, clock discipline, leap-second handling |
| unsynchronized | leap indicator 3, stratum 16 | a correct client ignores the server; a careless one takes its time |
| kiss-of-death | stratum 0 with the code `RATE` (poll less often), `DENY` or `RSTR` (stop using the server, as RFC 5905 says) | the back-off of the client; chrony reacts to `RATE` only and treats the other codes as an unsynchronized answer |
| silence | no answer; the query is counted | no time at boot, fallback servers, retry back-off (a drop rule would not count the queries and would hit more than NTP) |
| an invalid answer | the origin timestamp is wrong, the transmit timestamp is zero, or the mode is not 4 (on a host whose clock is not synchronized: leap indicator 3 and stratum 16 as well, unless the fault has an absolute time) | a correct client discards it; a careless one is open to spoofing |

The **presets** are +1 year, -1 day, 1970, 2038 (five minutes before a signed 32-bit `time_t` overflows), NTP era 1 (five minutes before
the 32-bit seconds of NTP roll over), leap second (five minutes before the end of 2016-12-31 with a second inserted), unsynchronized and
kiss-of-death; the same eight are the built-in profiles `time-plus-1y`, `time-minus-1d`, `time-1970`, `time-2038`, `time-ntp-era-1`,
`time-leap-second`, `time-unsynchronized` and `time-kiss-of-death` (the profile editor of the web app keeps a time part but does not edit one: a
profile of your own with a time part is made with the API). A preset activated as a profile follows the rules of profiles: it takes the profile slot of its
scope (an active LTE profile of that device is replaced; to keep both, use the time fault form or `chaosctl time set`, which add a time overlay next to the
profile) and it is activated on a device, a group or a network, not on *Everything* or a remote network. A preview sentence under the form says what it will do. The traffic
fields name the **server the device asked** (an address, a prefix or a host name; ports default to 123): then only queries to that server get
the wrong time ("only `time.google.com` is wrong"), and the other servers of the device are answered correctly. Without it the fault applies
to every server the device asks. The ports 53, 67 and 68 are refused.

Things to know:

- **The change is a jump.** The served time jumps when a fault starts and jumps back when it ends (the second jump is often the more
  interesting test), and a device sees either only when it polls next, which may be minutes or hours. A scenario waits for the next
  query with the wait **NTP query seen** (`chaosctl wait ntp`) instead of guessing.
- **A time fault competes only with time faults**, by the rules of the other families (device before group before network, the newer first).
  A latency fault of the device does not cancel a wrong time. A delayed or asymmetric NTP path is a latency fault with the selector
  UDP port 123 (a delay in one direction shifts the offset a client measures by half of it).
- **What is not covered.** NTS (authenticated NTP) cannot be answered by a third party: a device that uses it gets no time from the gateway,
  and the Time panel notes the key-establishment connections (TCP 4460) that it saw. Block NTS-KE with a rule to make such a device fall
  back. HTTP `Date` headers, cellular time, GPS and the device's own RTC are not affected. IPv6 follows with the IPv6 milestone, and time
  faults are overlays only, like DNS faults and TLS cases.
- **The Time panel** of the device page shows the last query (when, how it was answered), the server asked where the gateway knows it (an
  address when a fault names one or the gateway sees the flow; "an external server (redirected)" for a hardcoded server nothing settles), the time served and its
  difference from the correct one, the time faults in force for the device, the counters (queries, left unanswered by a fault, over the
  rate limit), a note when the device tried NTS, and the last queries. The count over the rate limit is a sample: the server records at most one dropped query a second per device, so the number is not
that of the dropped queries. While the list of profiles is not loaded the panel says that the active time faults are not known, as an activated profile is a time fault only if it has a time part. It reads the state every five seconds. The event *NTP answered* (orange on the Overview) marks an answer that a time fault
  shaped; the server reports at most one per device and fault every ten seconds.
- **A scenario** has the step type *time* (the same fields as the dialog), the wait *NTP query seen* and the check *NTP queried*: the
  device asked the server in the window, whatever the answer was. Whether the device took the time is not visible on the network;
  its effect is (a TLS check, the device's own log). The run warns `zero_hit` for a time fault that shaped no answer, which usually means the
  device does not ask the gateway (a hardcoded server on a network without the redirect, which a time fault redirects anyway, or NTS).

From a script: `chaosctl time set offset --offset +400d --device esp32-42 --ttl 5m`, and the recipe in the
[cookbook](cookbook.md#a-device-whose-clock-is-wrong).

## TLS cases and interception

A **TLS case** is a certificate or handshake that is wrong in one way, shown to a device that connects to a port you choose: untrusted CA,
self-signed, expired, not yet valid, host name mismatch, and the handshakes that are reset, closed or stalled. The gateway redirects the
connection to its TLS responder. A device that accepts the broken certificate has a bug. The three cases signed by the gateway's own
**test CA** (expired, not yet valid, host name mismatch) can only be told from an unknown issuer by a device that trusts that CA, a
development firmware with the CA installed; download it with **Test CA** on the Faults screen or `chaosctl tls ca`, and mark the device
"trusts the test CA". Production firmware can be tested with the other cases without any trust.

**Interception** (the Interception screen, `chaosctl intercept`) goes further: the gateway decrypts the TLS of a device that trusts its
CA, and applies HTTP rules to the exchanges (answer with a status, delay, abort, change a header) and records them. It is an optional
part of the gateway (a container of its own) and is not validated on ARM64 ([release notes](release-notes/v1.0.0.md)); v1.0.0 left
the screen out of its scope, and since then the screen and `chaosctl intercept` are both supported ways to use it. It is enabled with `install.sh --interception`, or later with
`COMPOSE_PROFILES=interception` in `.env` ([install guide](install.md#3-start-the-containers)); without it the screen says that the
proxy does not run.

## DHCP actions

The **DHCP test actions** card on a device and on a network does what the DHCP server cannot be made to do by a device: *short lease*
(brings a renewal forward), *delete lease* (once), *force a new IP* (a device's reservation moves, so its renewal is refused and it asks for
a new address), *set options* (router, DNS server, domain, NTP server, any option) and *silence* (the server does not answer). They are
overlays: they end with their duration. The DHCP leases of a network, its reservations and their state are on the Networks screen.

## Scenarios and runs

A **scenario** is a timeline: steps at offsets (a profile, a fault, a rule, a DNS fault, a TLS case, a DHCP action, a WireGuard action,
a time fault, a capture start or stop, a wait, a removal, a restore), and **checks** that say what the device must do. The Scenarios screen lists
them with the target, length, steps and last result; a scenario has the tabs *Timeline*, *YAML* and *Runs*. Press **Run**: the page
shows the run live (the current step, checks turning to passed or failed), and the artifacts appear at the end (JUnit, JSON, events,
captures). **Abort** ends a run and removes its overlays.

```yaml schema=Scenario
name: mqtt-outage
target: {device: esp32-42}
capture: true
steps:
  - {id: normal,  at: 0s,  profile: normal}
  - {id: slow,    at: 10s, fault: {latency: 200ms, jitter: 50ms}}
  - {id: lossy,   at: 20s, fault: {latency: 200ms, jitter: 50ms, loss: 10%}}
  - {id: cut,     at: 30s, rule: {action: drop, protocol: tcp, ports: [8883], cut_existing: true}}
  - {id: restore, at: 45s, restore: true}
checks:
  - {reconnected: {protocol: tcp, ports: [8883]}, window: {from: restore, within: 30s}}
  - {dns_query_seen: {name: broker.example.com}, window: {from: restore, within: 30s}}
```

- Every step creates or **replaces** an overlay owned by the run: `lossy` has the same key as `slow` (same family, same traffic), so it
  replaces it with its complete parameter set. `remove: <step>` removes one step's overlay, `restore` all of them.
- A `wait` step (`online`, `connected`, `dns_query`, `ntp_query_seen`) holds the timeline until its condition is true; later steps shift by the waiting time,
  and a timeout ends the run as `error`.
- Before the first step a run checks that the device is online, uses the gateway's DNS (when the scenario has DNS or host name
  steps) and has no foreign overlays on it; if not, the run ends as `error` and says why.
- **Only one run per target** (device, group or network) at a time; the others wait in `queued`.
- A fault or rule that matched no packet gives the warning `zero_hit`; with `zero_hit: error` the run fails. A "passed" run whose fault
  never hit proves nothing.
- Checks read the connection table: a packet that the gateway drops leaves no entry there. `traffic_not_seen` passes for a device that keeps
  sending to a blocked destination, and `traffic_seen` of it fails. Use the counters of the rule to see the blocked packets.
- The run timeline records when each step was handed to the engine and when its apply was verified; a step more than 100 ms late gets the
  warning `step_late`. On slow hardware the apply takes longer; the report shows both times.
- A run ends as `passed`, `failed` (a check failed), `error` (a step or precondition could not be executed) or `aborted`.

YAML is the import and export format, so scenarios can live in git; a CI job can run a file from its own branch without storing it
([cookbook](cookbook.md)).

## Captures

The **Captures** screen records the packets of a device, a network or a selector (for example "group sensors to TCP 8883") as pcapng,
with a ring buffer, a size limit and the quota of the volume. You can download a capture while it runs and open it in Wireshark. A
capture of a device shows the device's frames before NAT, and of a WireGuard network the raw IP packets. The storage card shows how much
of the quota is used and the free space of the volume; below 10 % free space running captures stop and new ones are refused. Captures
that hold decrypted traffic or TLS keys are marked SENSITIVE and need the full-access scope. The uplink can only be captured as a
whole (its packets cannot be told apart after NAT), and the clients of a *management* WireGuard network are never recorded. A scenario
with `capture: true` attaches its capture to the run.

## Diagnostics and probes

**Diagnostics** runs a check from the gateway or from a probe: *Path* (DNS, route, TCP and TLS one after the other up to the first step
that fails, with the result in one line such as "DNS ok, route ok, TCP ok, TLS certificate expired"), *Ping* (loss and round trips), *TCP*,
*UDP*, *DNS* (the gateway's proxy or a server of your choice), *HTTP(S)* and *TLS* (certificate details). From the gateway's own
address a diagnostic does not meet a device's faults; from a **probe** it does.

A **probe** is a virtual client in a test network (a network namespace on the network's bridge) that gets its address by DHCP and can be
targeted by rules, faults and profiles like a device. The Probes card lists them with their address and state and offers *Diagnose from
here* and *Measure…*; **Add probe**, edit and remove go through the draft like the port forwards (`chaosctl probe add`). **Measure**
checks on the probe that a profile or fault does what it says (latency, jitter, loss, rate, within the tolerances of the test): the
self-test of the link before you trust a result. A profile measured on a loaded small machine (a Raspberry Pi) can miss its tolerance
because of the machine, not of the fault.

## Networks, WireGuard and port forwarding

**Networks** has a card per test network, the management network and the uplink. A test network has its subnet and gateway address, the
ports attached to it, DHCP (pools, lease time, reservations, options), DNS (the DNS domain, static entries, redirect of hardcoded DNS; [Device names and
domains](#device-names-and-domains)), the time
service (on or off, redirect of hardcoded NTP servers) and the DHCP leases. The test interfaces belong to the gateway alone: the operating system must not configure them (the setup and the preflight say
what to remove). IPv6 is blocked in this version.

- **WireGuard networks** are a *hub* with many clients (a remote lab host, a phone that tests from outside, with *client networks*: the
  subnets behind a client) or a point-to-point *link* to another site. A client's configuration is exported as a wg-quick file, a QR
  code or a zip; the private key is shown once if you asked for that. A WireGuard network can have a DNS domain and static entries
  too: its clients get names in it, and the export names the domain ([Device names and domains](#device-names-and-domains)). A WireGuard network has a role: *test* (the clients are test
  clients, subject to rules and faults) or *management* (the administrator's tunnel, never impaired or recorded, and confirmed like any
  change that could lock you out). Tunnel faults (latency, loss, blackout, flapping of the encrypted traffic) and WireGuard actions
  (peer off, wrong key, endpoint blocked) test how a client copes with a bad link.
- **A new client's configuration** opens by itself once the apply that added it succeeded: the QR code, **Download** (the `.conf`
  file) and **Copy to clipboard**, all from one export. On a management hub it opens after **Confirm**; a rolled-back or failed
  apply opens nothing. Several new clients open one after the other. A client with *export once* is exported by that opening, so save
  or copy its configuration then; a dialog closed before the export arrived shows it at the next *Configuration* of the row, and after
  that only the placeholder is left. *Copy to clipboard* copies
  exactly the text the download saves, also when the UI is opened over plain HTTP; when the browser refuses it, the dialog says so and
  selects the text for Ctrl+C. The copied text holds the client's private key like the file, so do not paste it where others read it.
  A link's *Remote configuration* and *BIRD snippet* have *Copy to clipboard* too.
- **Rename** in a client's row changes its name and nothing else, through the draft like any change: the row says "Renamed from rA
  once applied" until the apply. The client keeps its id, its keys and its tunnel, so the device needs no new export; after the
  apply its export is `<new name>.conf` with the new name in its comment line, and events and metrics carry the new name. The new
  name is checked like a new client's (unique among clients and devices, and its DNS name neither `gw` nor another's in the hub's
  domain), and the dialog says how the DNS name changes (`ra.vpn.internal` to `rd.vpn.internal`). What still uses the old name has
  to follow: scripts that look the client up by name (`chaosctl wg export lab-hub rA`, the API by name; use the id instead) and
  rules or faults that match the old DNS name as a host name. A rename on a management hub waits for confirmation like any change
  of it.
- **Routing**: static routes and BIRD (BGP, OSPF, Babel) towards other sites over links, with import filters, protected prefixes and
  a maximum number of prefixes, so a remote site cannot divert your traffic. Learned routes live only in the gateway's own tables.
- **Port forwarding** (on the uplink and management cards) forwards a port of the gateway's address to a device, for a remote
  lab host or a tester that must reach a device. A rule whose source is the device also covers connections that reach the
  device through a forward, by the initiator's side: a rule "device X to uplink: drop" stops forwarded connections to X as well.
  The device's faults apply to forwarded connections too, matched the same way (a fault's ports are the device's port, its
  destination is the peer): device, group, network and global faults, of the kinds impairment and MTU (DNS faults, TLS cases,
  time faults and DHCP actions concern what the device asks for itself and do not apply). Upload and download are seen from
  the device: a fault "download 500 ms" delays what reaches the device, on its own connections and on forwarded ones. With a
  forward from the management network, the management interface is shaped too; traffic without a fault (the web app, the API,
  SSH) passes it unchanged. `explain` of a forwarded connection lists its faults like those of any other.
- The **Linux** view (technical view) shows the nftables, tc and routes the gateway has made, for people who want to check.

## Changing the configuration

You edit a **draft**; nothing changes until you apply it. Changes of the configuration (devices, networks, rules, persistent faults,
profiles, scenarios, probes, port forwards) pile up in the draft and a bar at the bottom says "N changes · not applied yet" with
**Discard** and **Preview & apply**. The preview is a drawer marked "dry run · nothing changed yet": what changes in plain terms (rule,
field, old to new) and, expandable, the Linux changes behind it. **Apply** makes a revision and puts it in force after the gateway has
verified it in the kernel (a toast tells how long that took); if the apply fails, the previous revision is restored and the drawer says
which step failed.

- **Commit-confirm.** A change that could lock you out (the management interface, the binding of the UI and API, a management WireGuard
  network, the gateway's protection) waits for you: an orange banner counts 60 seconds down, with **Confirm** and **Roll back now**.
  When nobody confirms, the previous revision comes back by itself. Other changes are disabled until it is decided.
- **Two editors at once.** Every change names the revision it is based on. If a test or another person applied a revision meanwhile,
  a dialog tells who changed what, and you can show their change, reload and reapply yours, or discard yours. Nothing is overwritten
  silently.
- **Overlays survive an apply**; one that refers to something the new revision deletes blocks it (listing the references) unless you
  choose to remove those overlays and abort their runs.
- **Revisions** are immutable and can be compared, exported (secrets only when you ask) and cloned: the way back to any earlier state is
  a new revision of it.

## API tokens

A test script signs in with an API token, not with the admin password. **API tokens** at the bottom of the navigation lists the
tokens of the gateway, newest first: name, scope, when it was made, when it was last used and when it expires (an expired token is
marked **Expired**; it no longer works but stays in the list until you revoke it). The value of a token is never listed. When it was
last used is kept in memory only, so after a restart of the gateway it reads "never" until the token is used again.

- **Revoke** asks once and then removes the token: every new request with it is refused (`401`) at once, and an event stream it
  opened before ends within 15 seconds. A test that still uses it fails, so revoke a token only when nothing needs it any more. The
  button and the question name the token with the first characters of its id, as names may repeat. Revoking removes the token
  only, not what it started: its faults stay until they expire, its runs and captures until they end, and the token can no longer
  `reset` them itself. To stop a job's faults, remove them under **Faults** (or `chaosctl reset --all`), abort its run on the run's
  page and stop its captures under **Captures**.
- **New token** asks for a name, the scope and when the token expires:
  - *read*: reads everything but the tokens and the audit log, including the download of captures not marked sensitive, changes
    nothing;
  - *overlays*: what a CI test needs (faults, overlays, runs, captures, diagnostics, `reset` of its own overlays), but not the
    configuration; it is preselected;
  - *full*: everything the admin can, including the configuration, more tokens and the export of WireGuard keys.

  The expiry is 30 days, 90 days (preselected), a year, never, or a time of your choice like `14d` or `12h` (1 hour to 3650 days);
  the dialog shows the date it ends.
- **The value is shown once**, in the dialog that answers **Create token**. Copy it there: the gateway keeps only its hash, and when
  the dialog closes (**Done**, Escape or the X; a click outside does not close it) the value is gone from the page. A token you did not
  copy is revoked and made anew. After **Create token** the focus is on **Copy token**. While the token is being made the page cannot
  be left; a tab closed in that moment loses the value, and the token then shows up in the list unused, to be revoked. When the
  gateway stops answering while the token is being made, the dialog gives up after a few seconds and says that the token may exist
  without its value.
- Under the value the dialog has two lines to copy: an `export CHAOSGW_URL=… CHAOSGW_TOKEN=…` line for `chaosctl` and a `curl` call
  that checks the token. Their address is the one your browser used; a CI runner on another network may need another one. Over plain
  HTTP the dialog warns that the token travels unencrypted. Over HTTPS with the gateway's self-signed certificate the export line
  also sets `CHAOSGW_FINGERPRINT`; behind a proxy that ends TLS with its own certificate that fingerprint does not fit, and
  `chaosctl` needs `--ca-cert` instead.

The page needs a session with the scope *full*, which the admin session has. The same is possible from a script with
`chaosctl token list|create|revoke` or the API ([the API guide](api-guide.md#tokens-and-scopes)).

## Activity: who changed what

**Activity**, the last entry of the navigation, has two tabs:

- **Audit log** lists who changed what, newest first: when (in your browser's time zone, with how long ago), who (the admin user,
  a token or a run by its name and the first characters of its id, or the gateway itself), through what (the web app, the API,
  `chaosctl` or the host's command line, or the system), what happened in words (a failure in red, a download of keys in amber),
  the object with a link to its page, and the detail (a failed login names the address it came from). A revision links to every
  entry about it. The filters (action, who, through what, the object, the last hour to the last 30 days) are applied by the
  gateway, so they search the whole log, and they stay in the address, so a filtered view can be bookmarked or sent. The list shows
  100 entries at a time; **Show older** reads the next ones. **Download** saves what the filters match as a file of JSON lines,
  oldest first; the download is itself in the log. New entries appear without a reload.
- **Live events** lists what the gateway reported since the web app was opened: devices going online and offline, leases, DNS and
  time faults that acted, TLS handshakes, routing changes, and so on, the last 200, each linked to what it is about. The gateway
  keeps no history of these events: what happened while no browser was open is in the audit log when it was a change, and in the
  report of a run when it happened during one.

The gateway keeps an entry of the audit log as long as `settings.retention.audit` of the configuration says, a year by default,
and at most 100,000 entries; a revision that shortens it drops the older entries when it is applied. Past the bound the oldest half goes, the renewals of
faults and runs and the diagnostics first. The audit log names the logins with their addresses and the tokens, so the page needs a
session with the scope *full*, which the admin session has; a token with the scope *read* cannot read the log. From a script:
`chaosctl audit` (for example `chaosctl audit --since 24h --action revision`) or the API ([the API guide](api-guide.md#the-audit-log)).

## From a test: chaosctl

`chaosctl` puts the gateway into a test script. It takes `CHAOSGW_URL` and `CHAOSGW_TOKEN` (a token with the scope `overlays`; make
one on the [API tokens](#api-tokens) page of the web app or with `chaosctl token create`) from the environment:

```sh run
chaosctl fault set --device esp32-42 --latency 200ms --loss 5% --ttl 1m
chaosctl explain --device esp32-42 --dst 203.0.113.10 --protocol tcp --port 8883 | sed -n 1,2p
chaosctl reset
```

```text output
esp32-42 (10.10.0.31, network IoT, esp32-42.iot.internal) -> 203.0.113.10 tcp/8883
removed 1 overlays, aborted 0 runs (generation …)
```

`explain` names the devices by their DNS names: the source line ends with the device's name when it resolves (above: IoT has the
domain `iot.internal` since the example of [Device names and domains](#device-names-and-domains)), and a destination that is a name of one of the gateway's domains is resolved from it, judged with its address
and shown with the device it belongs to (`-> kamera-flur-1.lab.internal (10.10.0.11, device Kamera_Flur_1)`), or as
`(NXDOMAIN in lab.internal)` when the domain has no such name. The **Explain** card on the Faults page shows the same above the verdict:
*From ESP32-42 (10.10.0.42, network IoT, esp32-42.iot.internal) to broker.iot.internal (10.10.0.31, device broker)*, or
*(no address in the gateway's DNS)* for a name the domain does not have.

A profile is activated with `chaosctl with --profile` for the length of a command, or with `profile apply` or `overlay create`. The most used commands: `fault set`, `dns set`, `tls set`, `dhcp set`, `time set`, `overlay list|create|delete|renew`,
`run -f scenario.yaml --wait --junit report.xml`, `wait device`, `wait ntp`, `with … -- command`, `explain`, `device show`, `reset`, and with the full scope
`probe add|remove`, `device set --dns-name`, `wg export`, `token list|create|revoke`, `audit` and `certificate install|reset` (`certificate show` needs only `read`). Every command has `--help` with examples; the exit codes are in the
[API guide](api-guide.md#clients).

## Security

- The web app and API listen on the **management network** over HTTPS (a self-signed certificate until you
  [install your own](install.md#https-certificate)), plus the loopback of the host. A device under test, a probe and a WireGuard test
  client cannot reach them.
- The admin signs in with a password (argon2id; failures are limited, with waits that double up to 15 minutes). Scripts use API tokens
  with one of three scopes (*read*, *overlays*, *full*); a token's value is shown once and only its hash is kept. The web app shows it in the dialog that
  creates it and forgets it when the dialog closes; tokens are listed and revoked on the [API tokens](#api-tokens) page. The scope *overlays*
  is not tied to one device: it can impair any target, aim diagnostics at any address the gateway reaches and download unencrypted
  captures of any device, so treat such a token as a lab-wide credential. Secrets (WireGuard keys,
  the HTTPS key, credentials) never appear in a response, an event, the audit log or a log, except where you ask for a key by name.
- Every change is written to the audit log (who, when, through the web app or the API), including each diagnostic that was run.
- Only the executor container is privileged; it accepts a closed list of typed operations over a Unix socket. The API runs without
  capabilities as an unprivileged user.
- The interception proxy and TLS cases need the device to trust the gateway's CA only for the cases that say so; the CA is yours alone
  (two CAs: the test CA that development firmware trusts, and an unknown one that nobody trusts).

## What it does not do

IPv4 only (IPv6 forwarding is blocked, so faults cannot be bypassed over IPv6); no VLANs yet; time faults reach a device only through NTP (not NTS, HTTP `Date`, cellular time, GPS or an RTC); on a
connection that reaches a device through a port forward only the impairment and MTU faults apply, and an ICMP MTU fault reaches a
peer of the management network only in the management interface's own subnet; QUIC (HTTP/3) is not intercepted (block UDP 443 instead);
hostname rules depend on what the gateway's DNS handed out; a PMTU fault with ICMP is cached by the server for the shared NAT address
for up to ten minutes, which can affect other devices that talk to the same server (the MSS clamp has no such side effect). The
[release notes](release-notes/v1.0.0.md) list what is not validated yet.

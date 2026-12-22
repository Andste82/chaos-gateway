# Troubleshooting

What to look at when the gateway does not do what you expect: first the **preflight checks**, which find most problems of the host
before they show as strange behavior, then the symptoms in the order they usually appear. When the gateway cannot apply its
configuration at all, go to the [recovery instructions](recovery.md).

## Contents

- [Where to look](#where-to-look)
- [The preflight checks](#the-preflight-checks)
- [Symptoms](#symptoms)

## Where to look

| What | How |
|---|---|
| Is the gateway healthy? | `GET /api/v1/system/health` (a status per component: `api`, `executor`, `svcns`, `dns`, `tls`, `tls_proxy`, `ntp`, `kea`, `bird`) |
| Is it in safe mode? | `GET /api/v1/state`: `safe_mode`, `safe_mode_reason`; the red banner of the web app |
| What is wrong with the host? | `GET /api/v1/system/preflight` or `docker compose logs exec \| grep preflight` |
| Why did a change fail? | the response of the apply (`apply_failed`, `verify_failed`, `validation_failed` with pointers), the event `apply_failed`, `docker compose logs api` |
| What happens to this traffic? | `GET /api/v1/explain` / `chaosctl explain` / the **Explain** buttons of the web app |
| Is my fault hit by any packet? | the counters of the overlay (`GET /overlays/{id}`), and the `zero_hit` warning of a run |
| Did the device ask the NTP server, and what did it get? | the *Time* panel of the device page, `GET /api/v1/devices/{id}/ntp`, `GET /api/v1/ntp/queries?device=`, `chaosctl wait ntp <device>` |
| What happened? | the Activity screen of the web app: the audit log (`GET /audit` or `chaosctl audit`: who changed what, via UI or API; scope `full`) and the live events (`GET /events`) |

```sh run
curl -sS -H "Authorization: Bearer $CHAOSGW_TOKEN" "$CHAOSGW_URL/api/v1/system/preflight" | jq -c '.checks[] | {id, status}'
```

```text output
{"id":"preflight","status":"warn"}
{"id":"interface.lan0.os_config","status":"ok"}
```

(The simulated gateway of the documentation's tests has no host to inspect, so its report holds only the checks of its interfaces and
the warning `preflight` (no host check ran); a real gateway also has the kernel, module and host checks listed below.)

## The preflight checks

At every start the API checks what it can see of the host (the kernel and its modules) and the executor checks the host it runs on. The
executor writes its result into its log (`docker compose logs exec | grep preflight`); the API keeps its own only in the report.
`GET /api/v1/system/preflight` and the setup wizard show the same lines, with one more check per host interface that may
become or is a test interface. Each line has an `id`, a status (`ok`, `warn`, `fail`), a message and, when something is wrong, a `fix`.
A failed check does not stop the gateway: it is a thing to repair, and the parts that do not depend on it go on working. The
status of the report is the worst status of the checks of the host and of the interfaces that are assigned to a test network.

| Id | Status when wrong | What it looks at | What to do |
|---|---|---|---|
| `kernel.version` | fail | the host's kernel is at least 6.8 | boot a kernel of 6.8 or newer (Ubuntu 24.04 and 26.04 ship one) |
| `module.<name>` | fail (warn for the VLAN module, needed only after V1) | one line per kernel module the gateway needs (`sch_netem`, `sch_htb`, `cls_fw`, `nf_tables`, `nft_nat`, `wireguard`, ...), with the feature that needs it | `linux-modules-extra-$(uname -r)` for a kernel without them (cloud kernels); the host setup loads them now and at boot |
| `host.tools` | fail | `ip`, `tc`, `nft`, `ethtool`, `conntrack`, `iptables`, `wg`, `bird` are in the executor's image | pull the image again: it holds every tool the executor runs |
| `host.iptables` | warn | `iptables` of the image uses the nf_tables backend, so Docker's `DOCKER-USER` chain is the one the gateway edits | on the host: `update-alternatives --set iptables /usr/sbin/iptables-nft`, restart Docker |
| `host.modules` | fail | the modules are loaded; those that exist and are not loaded yet are loaded by the executor | the extra kernel modules for the host's kernel, or a standard Ubuntu kernel; the executor mounts the host's `/lib/modules` |
| `host.kernel` | warn | listed only when the executor cannot read the host's kernel release (`uname`), so the kernel modules could not be looked up for it; the line is absent when the release is read | restart the executor and read `docker compose logs exec` |
| `host.ip_forward` | warn | `net.ipv4.ip_forward` is on (the first apply switches it on) | the host setup makes it permanent (`/etc/sysctl.d/90-chaos-gateway.conf`); a reboot switches it off again until the first apply |
| `host.ping_group_range` | warn | the API container may open an unprivileged ICMP socket (the ping of the diagnostics) | the host setup writes the sysctl; see [the ping](install.md#diagnostics-the-ping-needs-a-sysctl-of-the-host) |
| `host.proc_sys` | fail | `/proc/sys` is writable in the executor's container | the executor container must be privileged, as in `compose.yaml` (`deploy/compose.executor.yaml`) |
| `host.netns` | fail, warn | a network namespace can be created, and `/run/netns` is shared with the host (`rshared`) | the executor's mounts in `compose.yaml`: the host's `/run/netns` with propagation `rshared` |
| `host.firewall` | warn | no other firewall (`ufw`, `firewalld`, an `nft` table of your own) whose drop verdicts would hit test traffic | allow the traffic of the test networks there, or stop it (`ufw disable`, `systemctl disable --now firewalld`) |
| `host.docker_pools` | warn | no address range of Docker's bridges or `default-address-pools` overlaps an address of the uplink, the management interface or a test network | give Docker other ranges (`default-address-pools` and `bip` in `/etc/docker/daemon.json`, restart Docker) or other addresses to the gateway's networks |
| `host.clock` | warn | the host clock is synchronized (`adjtimex` reports a disciplined clock whose maximum error is at most 1 s); the NTP server of the gateway serves this clock | start a time service on the host (`chrony`, `systemd-timesyncd`) and wait until `timedatectl status` says `System clock synchronized: yes`; until then the server answers with stratum 16 and leap indicator 3, so a correct client ignores it |
| `host.data.<dir>` | fail | the directories below `/var/lib/chaosgw` exist and belong to the API's user (65532); the secrets are mode 0700 | `sudo sh /opt/chaosgw/host-setup.sh --data-only` |
| `interfaces.os_config` | warn | the executor reads the host's netplan, NetworkManager and systemd-networkd configuration (mounted read-only below `/host`) | give the executor the host's `/etc` and `/usr/lib/systemd/network` read-only (`compose.yaml` does) |
| `interface.<name>.os_config` | fail for an interface assigned to a test network, warn for a candidate | the operating system configures this interface (netplan, NetworkManager, systemd-networkd), which a test interface must not have: it would put an address or a DHCP client on a port of a test network | the `fix` of the line says what to remove (the netplan entry, the NetworkManager connection, the networkd file) and the host setup writes the rule that keeps networkd off the interface (`--test-interface`); then `sudo netplan apply` |
| `host` | warn | the executor's checks could not be read, or the host cannot be inspected from the API container | start the executor; check that the API reaches its socket (`docker compose logs exec`) |
| `preflight` | warn | no check has run in this process | restart the API container |

The setup wizard asks the same checks before the first apply, and the unauthenticated `GET /api/v1/setup` carries only their status and
fix, not the messages (those hold tool versions and the names of other firewalls' tables); the executor's log has the full text.

## Symptoms

**The web app does not open after the first start.** The wizard listens on every address of the host that is not on a test network,
port 8443 (`CHAOSGW_UI_PORT` in `.env` changes it). `docker compose ps` must show every container healthy; `docker compose logs api` shows
the listener and the setup token. The browser warns about the self-signed certificate until you
[install your own](install.md#https-certificate). After the setup the UI and API listen on the management network only: use the
address of the management interface.

**The setup was applied and the browser lost the gateway.** The first revision waits for confirmation for 60 seconds and rolls back by
itself when nobody confirms; the setup opens again with a new token in the log. Check that you connect from the management network.

**`GET /system/health` says `degraded`, the DNS proxy has not polled.** Normal until the first configuration is applied, because the
DNS proxy fetches its configuration from the API and the link is made by the first apply. If it stays after the setup, look at the logs of
`api` and `dns`.

**`GET /system/health` says `degraded`, the NTP server has not polled.** The same as for the DNS proxy: the server fetches its
configuration from the API, and the link is made by the first apply. The component `ntp` is `disabled` while the gateway has no
service namespace. If it stays `degraded` after the setup, look at the logs of `api` and `ntp`. The detail of the component also says
when the host clock is not synchronized (the check `host.clock` of the preflight): the server then answers with stratum 16 and leap
indicator 3, and a device that checks the answer takes no time from it.

**A device gets no address.** [DHCP does not answer](install.md#troubleshooting-dhcp-does-not-answer): the port is `unmanaged` by
networkd, it has a link and is in the network's bridge, Kea listens on the bridge. A DHCP `silence` or `short-lease` action in force on
the device or network (`GET /overlays`) is the other cause.

**A device is not in the device list.** A device is listed when the gateway sees it (a DHCP lease or an ARP entry in a test network). Check
that it is on a port of a network (the Networks screen), and `GET /devices?origin=discovered`. A device behind another router can only be
told by its IP address, not by MAC.

**A device name does not resolve** (`<name>.<domain>`, issue #166). The device page (*DNS name*), `GET /devices/{id}` (`dns`) and
`chaosctl device show <device>` say what the gateway answers for it and why:

- `no_domain`: the device's network has no DNS domain (*DNS domain* in the network's settings), or the device has no network: none is
  configured and the gateway does not see it in one.
- `no_label`: the device's name gives no DNS label (it has no letter or digit); set a *DNS name*.
- `no_address`: the device has no fixed IP and the gateway sees no address for it (unplugged, not seen yet): the name is NXDOMAIN until
  it shows up (it gets a lease, or sends anything through the gateway).
- `outside_network`: the gateway sees the device only at addresses outside its network, its subnet and the networks behind its routes (a static address of another subnet, or the
  device is in another network than the one configured): the name is NXDOMAIN; fix the device's address or its network.
- `taken`: another device of the domain has the name (`taken_by`), or it is `gw`, the gateway's own name; set another *DNS name*. For a
  device with a configured network this is refused before it can happen; a device without one is placed by where it is seen.
- `shadowed`: a static DNS entry with the same name wins and gives its own address.
- `resolves`, and the device still cannot resolve it: the device does not ask the gateway. Its DHCP hands out other DNS servers (the
  preview warned with `dns_domain_bypassed`) and *Redirect DNS to other resolvers* (the network's settings) is off, or it uses DNS over HTTPS or TLS. `GET /dns/queries`
  shows whether its queries arrive. A DNS fault on the name (`GET /overlays`) is the other cause. The short name without the domain
  needs the search domain: DHCP option 15 is the DNS domain unless the network sets another, and a WireGuard client gets it from its
  exported configuration only when the hub has a domain and the client uses the gateway's DNS. A client that validates DNSSEC (a
  validating stub resolver, `systemd-resolved` with `DNSSEC=yes`) refuses the unsigned answers for `.internal` and the other private
  domains: give it a negative trust anchor for the domain.

A name that worked before resolves to the old address for up to 60 s (the TTL) after the device moved; the gateway itself follows the
new address within about a second. The reverse lookup of an address that is no device's goes upstream, as before: a public resolver
answers the private ranges with NXDOMAIN (AS112), and a resolver that applies RFC 8020 may then treat everything under that reverse
zone as missing, the gateway's own PTR records included, until its negative cache expires.

**My fault has no effect.** Work through it in this order:

1. `chaosctl explain --device <name> --dst <address> --protocol tcp --port <port>`: the fault must be listed as the winner of its
   family for exactly that traffic. A more specific fault (a device before a group before a network) or an overlay of another owner may
   win, and parameters are never merged. A fault matches the connections the device **initiates**; traffic towards a device (a
   port forward, a lab host) is judged by who started it.
2. The counters of the overlay: packets 0 means nothing matched. The destination may be a hostname the device does not resolve through
   the gateway's DNS (hardcoded DNS, DNS over HTTPS) or an address that changed, or the old DNS name of a device or WireGuard
   client whose DNS name changed since (a rename does not change the faults and rules that name it).
3. `GET /system/preflight`: a failed `host.modules` check (no `sch_netem`) means no fault can be applied; the apply would have failed
   with `apply_failed`.
4. The traffic is not the device's: the gateway's own traffic (management, updates, the WireGuard underlay) is never impaired, and
   diagnostics run from the gateway's own address do not meet device faults (use a probe).

**A write is refused with `capacity_exceeded`.** The faults would need more queues than the gateway can have on one interface (per-device
rate and queue limits create one class per matched device). Narrow the scope, or remove faults. `GET /capabilities` shows the limits.

**A run is `queued` for a long time, or a call answers `target_busy`.** Only one run may be active per target (device, group or
network; groups overlap, so a run on a device blocks a run on its group). `GET /runs?status=running` shows which; abort it, or start with
`?queue=false` to get the error at once.

**A run ends as `error` with `precondition target_online failed`.** The device was not online when the run started: check the cable,
DHCP, the device list. The other preconditions are `uses_gateway_dns` (the device does not query the gateway's DNS, needed when the
scenario has DNS or hostname steps) and `no_foreign_overlays` (an overlay of another owner is active on the target); a scenario can
skip a precondition with `preconditions.skip`.

**A device goes offline and online again and again.** A device that is quiet for the probe interval of its network (45 s by default)
gets an ARP request from the gateway and is offline when it does not answer it. A device that sleeps between its messages and does
not answer ARP meanwhile needs a longer probe interval (*Device presence: probe interval* in the network's settings), or `0s`, which
only counts its own signs of life and waits 60 s. A device the gateway cannot ask (one behind a router of the network, known by its
address only) is offline after the probe interval and 30 s more, or after 60 s when that is longer.

**A run passes, but with `zero_hit` warnings.** A fault or rule of the run matched no packet, so the run proves nothing about it. Is the
device talking to that destination and port during the step? Use `zero_hit: error` in the scenario to make this a failure.

**Everything is `503 unavailable`.** The gateway is in [safe mode](recovery.md#safe-mode).

**A ping in the diagnostics answers `cannot open an ICMP socket`.** The host's `net.ipv4.ping_group_range`
([install.md](install.md#diagnostics-the-ping-needs-a-sysctl-of-the-host)).

**A time fault has no effect, or the device never asks the gateway's NTP server.** The *Time* panel of the device page (or
`GET /devices/{id}/ntp`) says what the server saw: no `last_query` means no query arrived. Work through it:

1. A device is served a fault only when it **polls**: SNTP clients ask every few minutes to hours, and the served time jumps back when
   the fault ends, again at the next poll. Wait for it with `chaosctl wait ntp <device>` or the wait `ntp_query_seen` of a scenario.
2. The device must reach the server through the gateway. Kea hands out the gateway as NTP server (option 42) unless the network names
   others, its time service is off (Networks, *Time (NTP)*) or the gateway has no service namespace (the health component `ntp` is `disabled`); a
   hardcoded server is redirected by the network setting *Redirect NTP to other
   servers* or by the time fault itself. A WireGuard client has no DHCP and no such setting (the group *Time (NTP)* is for LAN networks): point it at
   the gateway's tunnel address; a time fault redirects its UDP 123 traffic. A server in the device's own segments (a lab server in the same network or behind
   its router) is never redirected, so no time fault reaches it: the preview warns with `ntp_server_inside`, and `explain` shows no time fault for it. The server
   answers only sources inside the address range of a test network; a query from another source address is ignored and not logged. `chaosctl explain --device <name> --dst <server> --protocol udp --port 123` lists the fault as the
   winner of the family `time` for that traffic. A fault for one server (`--to`) does not touch queries to another.
3. A device that uses **NTS** (authenticated NTP, key establishment on TCP 4460) gets no time from the gateway: the *Time* panel and the
   counter `nts_ke` of the device say that connections arrived. Block TCP 4460 with an access rule if the device should fall back to plain NTP.
   A device that sets its clock from an HTTP `Date` header, a cellular network, GPS or its own RTC is not affected by a time fault.
4. The counter `dropped` counts the log entries for queries over the rate limit (16 a second per device), which are not answered. The server
   records at most one such entry a second per device, so the number is a sample and not the number of dropped queries: a client that polls faster
   than that is polling too fast.
5. The detail of the health component `ntp` and the preflight check `host.clock` say when the host clock is not synchronized: the server
   then answers stratum 16, which a correct client ignores, also with an `offset`, `skew` or `leap` fault and with the invalid answers (their broken
   part applies on top); an `absolute` time, a kiss-of-death and `silence` are served as they are.

**A capture is refused or stops.** The volume has less than 10 % free space, or the quota of the captures is used up
(`GET /captures/storage`: `quota_bytes`, `used_bytes`, `free_percent`, `disk_low`), or eight captures already run. Delete old captures; the
oldest stopped ones are removed first when the quota is reached.

**Interception answers 502 or 503, or resets the connections.** The interception proxy is an optional container that starts with the
profile `interception` (`COMPOSE_PROFILES=interception` in `.env`, which `install.sh --interception` writes;
[install.md](install.md#3-start-the-containers)); its health is the component `tls_proxy` of the system health: `disabled` when the
proxy is not deployed, `degraded` when it has not polled for its configuration, and while an interception case is in force the
connections of the case are then reset. A server that the proxy refuses (its certificate does not verify, or a CA file for the
upstream servers that cannot be read) answers the device with a 502 page. The proxy is not validated on ARM64 hardware
([release notes](release-notes/v1.0.0.md#not-validated-on-arm64-until-the-hardware-lab-has-run)).

**A WireGuard client does not connect.** `GET /networks/{id}/clients`: the last handshake of the peer. No handshake means the packets do
not arrive: the endpoint in the client's configuration is the one the client can reach (a port forward from the router to
the gateway's `listen_port`, UDP), and the key pair matches (`key_mismatch` and `disable` overlays of a test are visible in
`GET /overlays`). `block_endpoint` drops the peer's UDP on purpose.

**Locked out by a rule or a fault.** A global fault never touches the gateway's own traffic, and the anti-lockout rule keeps the
control plane (UI, API, SSH) open from the management network, so a test cannot lock you out. A change of the management
configuration that does is rolled back by itself after 60 seconds ([recovery](recovery.md#a-change-locked-me-out)).

**chaosctl or a script gets `401 unauthorized` or `403 forbidden`.** `401` with *the token is invalid, expired or revoked*: the API
tokens page of the web app (or `chaosctl token list` with a token of the scope `full`) shows the token's expiry; make a new one there or
with `chaosctl token create`, as a value cannot be shown again. A `--token` or `--token-file` on the command line wins over both
`CHAOSGW_TOKEN` and `CHAOSGW_TOKEN_FILE`. `403` with *this operation needs the scope …*: the token's scope is too small (`read` for
dashboards, `overlays` for tests, `full` for the configuration, `wg export`, `device set` and the tokens themselves).

**Too many failed logins (`429 rate_limited`).** The wait doubles with each failure up to 15 minutes, per client address. Wait, or
restart the API container.

If none of this explains it, the audit log and the event stream tell what the gateway did and when; `docker compose logs api exec` has
the details of every apply.

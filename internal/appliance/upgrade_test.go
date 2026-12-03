//go:build appliance

package appliance_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Andste82/chaos-gateway/internal/appliance"
	"github.com/Andste82/chaos-gateway/internal/store"
)

// Level 2 of issue #179 (plan §3.9, D41): an update from the previous published release to the image under test, the way a user
// makes it, on a clean Ubuntu host in a VM. The unit of the test is what the gateway keeps across the update; level 0
// (TestTheDataOfEveryEarlierReleaseOpensWithThisBuild) opens the data a release wrote, but it cannot see Kea's leases, the executor's
// state file or the containers, which only a real installation has.
//
//   - the previous release is installed as the installation guide says (install.sh from the GitHub release, the image from ghcr.io)
//     and set up with the wizard; a second revision adds a device for client A without a fixed address and a fault. On Ubuntu
//     appliance.UpgradeLatestOn it is installed as the README and the guide give it, without --version, so the gateway runs the tag
//     latest, which most installations do; on the others it is pinned with --version (appliance.UpgradeInstallFor). The two take
//     different branches of the previous release's update.sh: with latest, the update keeps the tag, which a pull of the new release
//     moves under the running containers (the test tags the image under test as latest), and the way back puts the tag on the old
//     image by its id (docs/recovery.md); pinned, the update names the version under-test and the way back the previous one;
//   - two devices get pool leases (no reservation), and neither asks again: their DHCP client ends after the lease without releasing
//     it, so Kea's lease database is the only place their leases are kept;
//   - the image under test is loaded and the update is made with the update.sh the previous release installed (not this checkout's):
//     afterwards every container runs the new image (by its id: with latest the name is the same) and is healthy, the gateway is not in safe mode and has the same active revision,
//     the same revision history and the same configuration, the token of the update still authenticates with its scope, the test CA
//     and the HTTPS certificate are the same, the executor's state file names the same interfaces, both leases are the same in the
//     API and in Kea's lease files (same address, MAC, hostname and expiry: B's lease can only come from Kea's lease database), and
//     A still reaches the server; the store is at this build's schema version (store.SchemaVersion);
//   - a network gets a `dns.domain` (a field 1.0.0 does not know), and the gateway answers the name of its address in it.
//
// What follows depends on the store's schema version of the previous release, read from its files (the test does not assume one:
// the nightly job names the release before the one being made, whichever versions they have):
//   - older than this build's (an update that migrates, as 1.0.0 to 1.1.0): each file has a .bak-v<old> backup of what the release
//     wrote; `update.sh --version <previous>` refuses (exit 4, "schema version <this build's>") without touching the containers;
//     the previous release started by hand on the migrated store (a downgrade that bypassed update.sh) stops with that message; the
//     way back of docs/recovery.md (`chaosgw schema-restore` of the new image, then `update.sh --version <previous>`, or with
//     latest `docker tag <old id> ...:latest` and `update.sh --no-pull`) brings the previous release back with the revisions as
//     they were at the update, the revision made since not listed and its id not used again;
//   - the same (an update between releases of one store version): nothing is migrated, and update.sh goes back to the previous
//     release (as above, without schema-restore) with the revisions as they are, the one made since included;
//
// either way the previous release then runs every container, applies the expected revision, and the token, the CA and both
// leases are kept.
//
// It runs only when CHAOSGW_APPLIANCE_PREVIOUS_VERSION names a published release (the nightly job `upgrade` sets it from its input
// previous_release, the repository variable CHAOSGW_PREVIOUS_RELEASE or the newest release before the commit, found in the tags by
// tools/releasedata/previous-release.sh) and CHAOSGW_APPLIANCE_IMAGE_TAR holds the image under test; the
// VM must reach github.com and ghcr.io. The exit 5 of an update (a gateway that does not come up) is not made here, as it needs a
// broken image: tools/deployscripts holds the text of its way back, and the restore itself is the last step here.
func TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts(t *testing.T) {
	amd64Only(t)
	previous := os.Getenv("CHAOSGW_APPLIANCE_PREVIOUS_VERSION")
	if previous == "" {
		t.Skip("CHAOSGW_APPLIANCE_PREVIOUS_VERSION is not set: name the published release to update from (see the job upgrade of .github/workflows/nightly.yml)")
	}
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`).MatchString(previous) {
		t.Fatalf("CHAOSGW_APPLIANCE_PREVIOUS_VERSION %q is not a version (1.0.0, without the v)", previous)
	}
	tar := os.Getenv("CHAOSGW_APPLIANCE_IMAGE_TAR")
	if tar == "" {
		t.Skip("CHAOSGW_APPLIANCE_IMAGE_TAR is not set: build the image under test and save it (see .github/workflows/nightly.yml)")
	}
	if !appliance.HasKVM() && os.Getenv("CHAOSGW_APPLIANCE_ALLOW_TCG") == "" {
		t.Skip("no /dev/kvm: level 2 needs a KVM-capable machine (plan Q1); CHAOSGW_APPLIANCE_ALLOW_TCG=1 runs it emulated")
	}
	if _, err := exec.LookPath("udhcpc"); err != nil {
		t.Fatal("udhcpc is not installed: the devices of the test get their leases with it (apt-get install udhcpc)")
	}
	for _, rel := range strings.Split(env("CHAOSGW_APPLIANCE_RELEASES", "24.04,26.04"), ",") {
		r, ok := appliance.Releases[strings.TrimSpace(rel)]
		if !ok {
			t.Fatalf("unknown release %q", rel)
		}
		t.Run(r.Name+"/three-ports", func(t *testing.T) { upgradeFromThePreviousRelease(t, r, previous, tar) })
	}
}

// the network of the level 2 configuration (appliance.GatewayConfig) and the objects the test adds to it
const (
	upgradeLAN    = "0b7c6a3e-1f2d-4c5b-9a8e-7d6c5b4a3f21"
	upgradeDevA   = "a1b2c3d4-0179-4a00-8b00-00000000000a"
	upgradeFault  = "a1b2c3d4-0179-4a00-8b00-0000000000f1"
	upgradeFault2 = "a1b2c3d4-0179-4a00-8b00-0000000000f2"
	upgradeDomain = "lab.test"
	upgradeDir    = "/opt/upgrade-test"
)

func upgradeFromThePreviousRelease(t *testing.T, rel appliance.Release, previous, imageTar string) {
	ctx, cancel := context.WithTimeout(context.Background(), appliance.UpgradeTestTimeout)
	defer cancel()
	const registry = appliance.ReleaseImage
	// the previous release by its version: what the way back of a pinned gateway and a downgrade that bypassed update.sh run
	oldImage := registry + ":" + previous
	loaded := env("CHAOSGW_APPLIANCE_IMAGE_TAG", "chaos-gateway:appliance")
	artifacts := filepath.Join(env("CHAOSGW_APPLIANCE_ARTIFACTS", t.TempDir()), strings.ReplaceAll(t.Name(), "/", "-"))
	cache := env("CHAOSGW_APPLIANCE_CACHE", filepath.Join(os.TempDir(), "chaosgw-appliance"))

	img, err := appliance.Fetch(ctx, nil, cache, rel)
	if err != nil {
		t.Fatal(err)
	}
	key, err := appliance.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	seed, err := appliance.WriteSeed(ctx, dir, appliance.Seed{Hostname: "chaosgw-upgrade", SSHPublicKey: key.Authorized})
	if err != nil {
		t.Fatal(err)
	}
	top := appliance.Topology{Prefix: "u" + strings.ReplaceAll(rel.Name, ".", "")[:2] + "3", SecondClient: true}
	if err := top.Validate(); err != nil {
		t.Fatal(err)
	}
	h := appliance.Host{}
	plan := top.Plan()
	if err := h.Up(ctx, plan); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Down(context.Background(), plan) })
	names := top.Names()
	script := filepath.Join(dir, "server.py")
	if err := os.WriteFile(script, []byte(serverScript), 0o644); err != nil {
		t.Fatal(err)
	}
	bg(t, h, append(append([]string(nil), hArgv(h)...), "ip", "netns", "exec", names.NSServer, "python3", script)...)

	vm, err := appliance.Boot(ctx, h, dir, img, seed, top.NICs(), appliance.GatewayMgmt, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		lctx, lcancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer lcancel()
		if err := appliance.CollectLogs(lctx, vm, artifacts); err != nil {
			t.Logf("collecting the logs: %v", err)
		}
		vm.Close()
	})
	bootWait := 6 * time.Minute
	if !appliance.HasKVM() {
		bootWait = 25 * time.Minute
	}
	if err := vm.WaitSSH(ctx, bootWait); err != nil {
		t.Fatal(err)
	}
	must := func(cmd string) string {
		t.Helper()
		out, err := vm.Must(ctx, cmd)
		if err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, out)
		}
		return out
	}
	output := func(cmd string) string {
		t.Helper()
		r, err := vm.Run(ctx, cmd+" 2>&1", nil)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return r.Stdout
	}
	// run runs a command whose exit status is part of the test
	run := func(cmd string) appliance.Result {
		t.Helper()
		r, err := vm.Run(ctx, cmd+" 2>&1", nil)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return r
	}
	must("sudo cloud-init status --wait")
	must("echo 'network: {config: disabled}' | sudo tee /etc/cloud/cloud.cfg.d/99-chaosgw-no-network.cfg >/dev/null")
	// the release GitHub marks as the latest, which install.sh without --version installs: the redirect of /releases/latest names it
	newest := ""
	if rel.Name == appliance.UpgradeLatestOn {
		if r := run("curl -fsSIL -o /dev/null -w '%{url_effective}' " + appliance.ReleaseRepository + "/releases/latest"); r.Exit == 0 {
			newest = path.Base(strings.TrimSpace(r.Stdout))
		}
	}
	inst := appliance.UpgradeInstallFor(rel.Name, previous, newest)
	if inst.Note != "" {
		t.Log(inst.Note)
	}
	// installed: what the gateway runs after the installation; target: the name under which the image under test is loaded and to
	// which the update goes (with latest the same name)
	installed, target := inst.Image(), registry+":"+inst.UpdateTag()
	t.Logf("%s is installed as %s, the update goes to %s", previous, installed, target)
	compose := "cd /opt/chaosgw && sudo docker compose"
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, c := range []string{compose + " ps -a", compose + " logs --no-color --tail 80 api", compose + " logs --no-color --tail 40 exec", compose + " logs --no-color --tail 40 kea", "cat /opt/chaosgw/.env"} {
			if r, err := vm.Run(context.Background(), c+" 2>&1", nil); err == nil {
				t.Logf("%s:\n%s", c, r.Stdout)
			}
		}
	})

	// ---- the previous release, installed as the installation guide says: the first run installs Docker, pulls the image and stops
	// at the netplan entry of the test interface; the second, after the entry is gone, starts the gateway
	install := inst.Command
	if r := run(install); r.Exit != 1 || !strings.Contains(r.Stdout, "delete the entry of lan0") || !strings.Contains(r.Stdout, "pulling "+installed) {
		t.Fatalf("the first install.sh of %s: exit %d\n%s", previous, r.Exit, r.Stdout)
	}
	freeLan0(t, ctx, vm, upgradeDir, must)
	if r := run(install); r.Exit != 0 || !strings.Contains(r.Stdout, "install: Chaos Gateway is running.") {
		t.Fatalf("install.sh of %s: exit %d\n%s", previous, r.Exit, r.Stdout)
	}
	for _, s := range []string{"exec", "api", "svcns", "kea", "bird"} {
		waitHealthy(t, ctx, vm, compose, s)
	}
	must("grep -q '^CHAOSGW_IMAGE=" + registry + "$' /opt/chaosgw/.env && grep -q '^CHAOSGW_VERSION=" + inst.Tag + "$' /opt/chaosgw/.env")
	// the containers keep the id of the image they were made from; with latest, it is the only name of the previous release left
	// once the tag has moved
	imageIDOf := func(ref string) string {
		return strings.TrimSpace(must("sudo docker image inspect -f '{{.Id}}' " + ref))
	}
	oldID := imageIDOf(installed)

	// ---- the setup wizard, with a DHCP pool of leases that outlast the test (appliance.UpgradeTestLeaseTime) and a static DNS entry
	setupToken := setupTokenOf(t, compose, output)
	cfg := strings.Replace(appliance.GatewayConfig(false), "    address: "+appliance.GatewayLAN+"/24\n", "    address: "+appliance.GatewayLAN+"/24\n"+
		"    dhcp:\n      pools: [{start: 10.10.0.100, end: 10.10.0.199}]\n      lease_time: "+fmt.Sprintf("%dh", int(appliance.UpgradeTestLeaseTime.Hours()))+"\n"+
		"    dns:\n      static_entries:\n        - {name: probe.iot.test, addresses: [10.10.0.5]}\n", 1)
	if !strings.Contains(cfg, "lease_time") {
		t.Fatal("the test configuration has no DHCP pool")
	}
	var cfgDoc map[string]any
	if err := yaml.Unmarshal([]byte(cfg), &cfgDoc); err != nil {
		t.Fatal(err)
	}
	api := &apiClient{t: t, ctx: ctx, vm: vm}
	const adminPassword = "correct horse battery staple"
	if st, m := api.call("POST", "/setup", map[string]any{"admin_password": adminPassword, "configuration": cfgDoc}, "X-Setup-Token: "+setupToken); st != 200 || m["revision"] != float64(1) {
		t.Fatalf("setup: %d %v", st, m)
	}
	st, session := api.call("POST", "/auth/login", map[string]any{"password": adminPassword})
	csrf, _ := session["csrf_token"].(string)
	if st != 200 || csrf == "" {
		t.Fatalf("login: %d %v", st, session)
	}
	if st, m := api.call("POST", "/revisions/1/confirm", nil, "X-CSRF-Token: "+csrf); st != 200 {
		t.Fatalf("confirm revision 1: %d %v", st, m)
	}

	// ---- the tokens, made now because the calls below use them: a read token for update.sh, a full one for the test
	token := func(name, scope string) string {
		t.Helper()
		st, created := api.call("POST", "/auth/tokens", map[string]any{"name": name, "scope": scope}, "X-CSRF-Token: "+csrf)
		v, _ := created["token"].(string)
		if st != 201 || v == "" {
			t.Fatalf("the %s token: %d %v", scope, st, created)
		}
		return v
	}
	readToken := token("upgrade-read", "read")
	fullToken := token("upgrade-full", "full")
	if err := vm.Put(ctx, upgradeDir+"/token", 0o600, strings.NewReader(readToken)); err != nil {
		t.Fatal(err)
	}
	// from here on only the tokens authenticate: no session cookie can stand in for them
	must("rm -f /tmp/chaosgw.jar")
	api.bearer = "Authorization: Bearer " + fullToken
	reader := &apiClient{t: t, ctx: ctx, vm: vm, bearer: "Authorization: Bearer " + readToken}
	waitBridge(t, ctx, vm, "br-iot")

	// revision 2: a device for client A without a fixed address (Kea has no reservation for it) and a fault on it
	rev2 := upgradeRevision(t, api, "upgrade: device A and a fault", func(c map[string]any) {
		c["devices"] = map[string]any{upgradeDevA: map[string]any{"name": "dev-a", "network": upgradeLAN,
			"identifiers": map[string]any{"macs": []any{appliance.ClientMAC}}}}
		c["faults"] = map[string]any{upgradeFault: map[string]any{"name": "upgrade-latency", "source": map[string]any{"device": upgradeDevA}, "latency": "5ms"}}
	})
	upgradeApply(t, api, rev2)

	// ---- two devices with pool leases; udhcpc ends after the lease without releasing it, so neither asks again, and the leases the
	// gateway lists after the update can only come from Kea's lease database
	a := newDevice(t, ctx, h, names, dir)
	a.hostname = "dev-a"
	b := &device{t: t, ctx: ctx, h: h, ns: names.NSClient2, script: a.script, out: filepath.Join(dir, "lease-b.out"), hostname: "dev-b"}
	ipA, routerA, _ := a.get()
	ipB, _, _ := b.get()
	pool := regexp.MustCompile(`^10\.10\.0\.1[0-9][0-9]$`)
	if !pool.MatchString(ipA) || !pool.MatchString(ipB) || ipA == ipB || routerA != appliance.GatewayLAN {
		t.Fatalf("the leases: A %s via %s, B %s; want two addresses of the pool via %s", ipA, routerA, ipB, appliance.GatewayLAN)
	}
	reaches := func(what string) {
		t.Helper()
		var lastErr error
		for i := 0; i < 15; i++ {
			if _, lastErr = a.client("curl", "-s", "-m", "5", "http://"+appliance.ServerAddr+":8080/"); lastErr == nil {
				return
			}
			time.Sleep(2 * time.Second)
		}
		t.Fatalf("%s: device A cannot reach the server through the gateway: %v", what, lastErr)
	}
	reaches("before the update")

	// ---- what the update must keep
	macs := []string{appliance.ClientMAC, appliance.Client2MAC}
	leasesBefore := upgradeLeases(t, api, macs)
	if leasesBefore[appliance.ClientMAC]["ip"] != ipA || leasesBefore[appliance.Client2MAC]["ip"] != ipB {
		t.Fatalf("the API lists the leases %v, the devices got A %s and B %s", leasesBefore, ipA, ipB)
	}
	keaBefore := keaLeasesOf(t, must, ipA, ipB)
	if keaBefore[ipA].HWAddr != appliance.ClientMAC || keaBefore[ipB].HWAddr != appliance.Client2MAC {
		t.Fatalf("Kea's lease files: %+v", keaBefore)
	}
	revisionsBefore := upgradeRevisions(t, api)
	activeBefore := upgradeActive(t, api)
	if activeBefore.id != rev2 {
		t.Fatalf("the active revision before the update is %d, want %d", activeBefore.id, rev2)
	}
	caBefore := upgradeCA(t, must, readToken)
	certBefore := must("sudo cat /var/lib/chaosgw/secrets/tls/cert.pem | sha256sum")
	execBefore := execInterfaces(t, must)
	if !slices.Contains(execBefore, "lan0") {
		t.Fatalf("the executor's state file does not name lan0: %v", execBefore)
	}
	// the store's schema version of the previous release, from its files: all of one version, not newer than this build's
	filesBefore := storeVersions(t, must, "")
	prevVersion, migrates, err := appliance.PreviousStoreVersion(filesBefore, store.SchemaVersion)
	if err != nil {
		t.Fatalf("%s: %v", previous, err)
	}
	backup := fmt.Sprintf(".bak-v%d", prevVersion)
	newer := fmt.Sprintf("schema version %d", store.SchemaVersion)
	t.Logf("%s writes the store at schema version %d, this build at %d: the update migrates it: %v", previous, prevVersion, store.SchemaVersion, migrates)
	scriptOf := func(image string) string {
		return must("sudo docker run --rm --entrypoint cat " + image + " /usr/local/share/chaosgw/update.sh | sha256sum")
	}
	installedScript := func() string { return must("sudo cat /opt/chaosgw/update.sh | sha256sum") }
	if installedScript() != scriptOf(installed) {
		t.Fatalf("/opt/chaosgw/update.sh is not the one of %s: the update would not be made with the script of the previous release", installed)
	}

	// ---- the image under test, under the name of the registry the installation names
	if err := vm.PutFile(ctx, imageTar, upgradeDir+"/image.tar.gz", 0o644); err != nil {
		t.Fatal(err)
	}
	// with latest, this moves the tag under the running containers, as the pull of a new release does
	must("gunzip -c " + upgradeDir + "/image.tar.gz | sudo docker load && sudo docker tag " + loaded + " " + target)
	newID := imageIDOf(target)
	if newID == oldID {
		t.Fatalf("the image under test is the image of %s (%s)", previous, oldID)
	}

	// ---- the update, with the update.sh the previous release installed
	// image is the id of the image a service's container runs (with latest, its name is the same before and after)
	image := func(service string) string {
		return strings.TrimSpace(must("sudo docker inspect -f '{{.Image}}' $(" + compose + " ps -q " + service + ")"))
	}
	containerID := func(service string) string { return strings.TrimSpace(must(compose + " ps -q " + service)) }
	if r := run("sudo /opt/chaosgw/update.sh " + inst.UpdateArgs() + " --token-file " + upgradeDir + "/token"); r.Exit != 0 || !strings.Contains(r.Stdout, "updated to "+target) {
		t.Fatalf("the update with the update.sh of %s: exit %d\n%s", previous, r.Exit, r.Stdout)
	}

	// ---- after the update; the leases first, before anything could make a device ask again
	leasesAfter := upgradeLeases(t, api, macs)
	if !reflect.DeepEqual(leasesAfter, leasesBefore) {
		t.Errorf("the leases after the update:\n%v\nbefore:\n%v", leasesAfter, leasesBefore)
	}
	if keaAfter := keaLeasesOf(t, must, ipA, ipB); !reflect.DeepEqual(keaAfter, keaBefore) {
		t.Errorf("Kea's leases after the update: %+v, before: %+v (a later expiry is a lease given again)", keaAfter, keaBefore)
	}
	if got := execInterfaces(t, must); !reflect.DeepEqual(got, execBefore) {
		t.Errorf("the executor's state file names %v after the update, %v before", got, execBefore)
	}
	for _, s := range []string{"exec", "api", "svcns", "kea", "bird", "dns", "tls", "ntp"} {
		waitHealthy(t, ctx, vm, compose, s)
		if got := image(s); got != newID {
			t.Errorf("after the update %s runs %s, want the image under test %s", s, got, newID)
		}
	}
	must("grep -q '^CHAOSGW_VERSION=" + inst.UpdateTag() + "$' /opt/chaosgw/.env")
	waitBridge(t, ctx, vm, "br-iot")
	if st, health := api.call("GET", "/system/health", nil); st != 200 {
		t.Errorf("GET /system/health after the update: %d %v", st, health)
	}
	if got := upgradeActive(t, api); got.id != activeBefore.id || !reflect.DeepEqual(got.configuration, activeBefore.configuration) {
		t.Errorf("the active revision after the update is %d, before %d; the same configuration: %v", got.id, activeBefore.id, reflect.DeepEqual(got.configuration, activeBefore.configuration))
	}
	if got := upgradeRevisions(t, api); !reflect.DeepEqual(got, revisionsBefore) {
		t.Errorf("the revisions after the update:\n%v\nbefore:\n%v", got, revisionsBefore)
	}
	if st, m := reader.call("GET", "/state", nil); st != 200 || m["active_revision"] != float64(rev2) || m["safe_mode"] != false {
		t.Errorf("GET /state with the read token after the update: %d %v", st, m)
	}
	// the admin password the previous release hashed with its own cost logs in with the new build
	if st, m := (&apiClient{t: t, ctx: ctx, vm: vm}).call("POST", "/auth/login", map[string]any{"password": adminPassword}); st != 200 {
		t.Errorf("the admin password of %s after the update: %d %v", previous, st, m)
	}
	// a valid document, so that only the scope can refuse it
	if st, m := reader.call("POST", "/revisions", activeBefore.configuration, `If-Match: "`+strconv.Itoa(rev2)+`"`); st != 403 {
		t.Errorf("the read token may write after the update: POST /revisions answered %d %v", st, m)
	}
	if got := upgradeCA(t, must, readToken); got != caBefore {
		t.Error("the test CA is another one after the update")
	}
	if got := must("sudo cat /var/lib/chaosgw/secrets/tls/cert.pem | sha256sum"); got != certBefore {
		t.Error("the HTTPS certificate is another one after the update")
	}
	reaches("after the update")
	// each file has this build's version; a migrated one has its backup at the previous release's
	filesAfter := storeVersions(t, must, "")
	var backups map[string]int
	if migrates {
		backups = storeVersions(t, must, backup)
	}
	for f := range filesBefore {
		if filesAfter[f] != store.SchemaVersion {
			t.Errorf("%s has the store schema version %d after the update, want %d", f, filesAfter[f], store.SchemaVersion)
		}
		if migrates && backups[f+backup] != prevVersion {
			t.Errorf("%s has no backup of version %d after the update (%v)", f, prevVersion, backups)
		}
	}
	if installedScript() != scriptOf(target) {
		t.Error("/opt/chaosgw/update.sh is not the one of the image under test after the update")
	}

	// ---- a field the previous release does not know: the network's DNS domain
	rev3 := upgradeRevision(t, api, "upgrade: a DNS domain", func(c map[string]any) {
		lan := c["networks"].(map[string]any)[upgradeLAN].(map[string]any)
		dns, _ := lan["dns"].(map[string]any)
		if dns == nil {
			dns = map[string]any{}
		}
		dns["domain"] = upgradeDomain
		lan["dns"] = dns
	})
	upgradeApply(t, api, rev3)
	if got := a.dns(appliance.GatewayLAN, "gw."+upgradeDomain); got != appliance.GatewayLAN {
		t.Errorf("the gateway's DNS answers %q for gw.%s", got, upgradeDomain)
	}
	reaches("with the DNS domain")

	// what the way back keeps: with a migration the revisions as they were at the update, else the revisions as they are now
	wantActive, wantRevisions := activeBefore, revisionsBefore
	if !migrates {
		wantActive, wantRevisions = upgradeActive(t, api), upgradeRevisions(t, api)
	}
	execID := containerID("exec")
	// wayBack is the update back to the previous release (after schema-restore when the update migrated): pinned, update.sh names
	// its version; with latest, which names the image under test now, the tag goes back on the old image by its id first and
	// update.sh runs without a pull (docs/recovery.md, "Going back to an older release")
	wayBack := func(args string) string {
		if inst.Latest {
			return "sudo docker tag " + oldID + " " + installed + " && sudo /opt/chaosgw/update.sh --no-pull " + args
		}
		return "sudo /opt/chaosgw/update.sh --no-pull --version " + previous + " " + args
	}
	if migrates {
		// ---- the update back to the previous release is refused before anything stops. A gateway of the tag latest names the
		// release by its version (docs/recovery.md), which it pulls, as it never had it by that name
		back := "sudo /opt/chaosgw/update.sh --no-pull --version " + previous
		if inst.Latest {
			back = "sudo /opt/chaosgw/update.sh --version " + previous
		}
		r := run(back + " --token-file " + upgradeDir + "/token")
		if r.Exit != 4 || !strings.Contains(r.Stdout, "not updating") || !strings.Contains(r.Stdout, newer) {
			t.Fatalf("the update back to %s: exit %d, want 4 with %q\n%s", previous, r.Exit, newer, r.Stdout)
		}
		if containerID("exec") != execID || image("exec") != newID {
			t.Errorf("the refused update touched the executor: %s -> %s, image %s", execID, containerID("exec"), image("exec"))
		}
		must("grep -q '^CHAOSGW_VERSION=" + inst.UpdateTag() + "$' /opt/chaosgw/.env")
		reaches("after the refused update")

		// ---- a downgrade that bypassed update.sh: the API of the previous release stops at the migrated store (docs/recovery.md)
		must(compose + " stop api")
		must("cd /opt/chaosgw && sudo env CHAOSGW_VERSION=" + previous + " docker compose up -d --no-deps api")
		waitLog(t, ctx, vm, compose, "api", newer, 2*time.Minute)
		// -a: a container that restarts in a loop may not be listed as running
		if got := strings.TrimSpace(must("sudo docker inspect -f '{{.Config.Image}}' $(" + compose + " ps -a -q api)")); got != oldImage {
			t.Errorf("the API of the bypassed downgrade runs %s, want %s", got, oldImage)
		}
		if st := strings.TrimSpace(output("sudo docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' $(" + compose + " ps -a -q api)")); st == "running healthy" {
			t.Errorf("the API of %s is healthy on the migrated store", previous)
		}
		must(compose + " stop api")

		// the way back: schema-restore of the image under test with the API stopped (the keys mounted read-only, which it checks),
		// then update.sh to the previous release
		r = run("sudo docker run --rm --network none --user 65532:65532 -v /var/lib/chaosgw/state:/var/lib/chaosgw/state -v /var/lib/chaosgw/secrets:/var/lib/chaosgw/secrets:ro --entrypoint chaosgw " + target + " schema-restore --state-dir /var/lib/chaosgw/state")
		if r.Exit != 0 || !strings.Contains(r.Stdout, "restored") || !strings.Contains(r.Stdout, fmt.Sprintf("the revisions made since (%d)", rev3)) ||
			!strings.Contains(r.Stdout, fmt.Sprintf("the active revision is %d", rev2)) || !strings.Contains(r.Stdout, "the WireGuard keys of the restored revisions are on this gateway") ||
			strings.Contains(r.Stdout, "were not checked") || strings.Contains(r.Stdout, "warning") {
			t.Fatalf("schema-restore: exit %d\n%s", r.Exit, r.Stdout)
		}
		r = run(wayBack("--no-wait"))
		if r.Exit != 0 || !strings.Contains(r.Stdout, "updated to "+installed) {
			t.Fatalf("the update back to %s after schema-restore: exit %d\n%s", previous, r.Exit, r.Stdout)
		}
	} else {
		// ---- one store version: the previous release reads the files as they are, and update.sh goes back to it
		r := run(wayBack("--token-file " + upgradeDir + "/token"))
		if r.Exit != 0 || !strings.Contains(r.Stdout, "updated to "+installed) {
			t.Fatalf("the update back to %s (the same store schema version %d): exit %d\n%s", previous, prevVersion, r.Exit, r.Stdout)
		}
	}
	for _, s := range []string{"exec", "api", "svcns", "kea", "bird", "dns", "tls"} {
		waitHealthy(t, ctx, vm, compose, s)
		if got := image(s); got != oldID {
			t.Errorf("after the way back %s runs %s, want the image of %s %s", s, got, previous, oldID)
		}
	}
	// no container of the project is left of the image under test (a service the previous release does not have, as ntp for 1.0.0)
	for _, line := range strings.Split(strings.TrimSpace(must(`sudo docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}} {{.Image}}' $(sudo docker ps -aq --filter label=com.docker.compose.project=chaosgw)`)), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] != oldID {
			t.Errorf("after the way back to %s the container of %s runs %s, not %s", previous, f[0], f[1], oldID)
		}
	}
	must("grep -q '^CHAOSGW_VERSION=" + inst.Tag + "$' /opt/chaosgw/.env")
	waitBridge(t, ctx, vm, "br-iot")
	waitFor(t, 3*time.Minute, fmt.Sprintf("the previous release to apply revision %d", wantActive.id), func() bool {
		st, m := api.call("GET", "/state", nil)
		la, _ := m["last_apply"].(map[string]any)
		return st == 200 && m["active_revision"] == float64(wantActive.id) && m["safe_mode"] == false && la != nil && la["result"] == "ok"
	})
	if got := upgradeRevisions(t, api); !reflect.DeepEqual(got, wantRevisions) {
		t.Errorf("the revisions after the way back (with a migration the one made since the update must not be listed):\n%v\nwant:\n%v", got, wantRevisions)
	}
	if got := upgradeActive(t, api); !reflect.DeepEqual(got.configuration, wantActive.configuration) {
		t.Errorf("the configuration of the active revision after the way back is not the one of revision %d", wantActive.id)
	}
	// the id of the revision made since is not handed out again
	if rev4 := upgradeRevision(t, api, "upgrade: after the way back", func(c map[string]any) {
		c["faults"].(map[string]any)[upgradeFault2] = map[string]any{"name": "upgrade-loss", "source": map[string]any{"device": upgradeDevA}, "loss": "1%"}
	}); rev4 <= rev3 {
		t.Errorf("the first revision after the way back has the id %d, not above the id of the revision kept aside (%d)", rev4, rev3)
	}
	if st, m := reader.call("GET", "/state", nil); st != 200 {
		t.Errorf("the read token after the way back: %d %v", st, m)
	}
	if got := upgradeCA(t, must, readToken); got != caBefore {
		t.Error("the test CA is another one after the way back")
	}
	if got := upgradeLeases(t, api, macs); !reflect.DeepEqual(got, leasesBefore) {
		t.Errorf("the leases after the way back:\n%v\nbefore the update:\n%v", got, leasesBefore)
	}
	reaches("after the way back")
}

// upgradeRevision makes a candidate from the active revision's configuration, changed by change, and returns its id. The whole
// document goes with application/json, which every release takes (the merge patch needs a content type apiClient does not send).
func upgradeRevision(t *testing.T, api *apiClient, message string, change func(map[string]any)) int {
	t.Helper()
	active := upgradeActive(t, api)
	change(active.configuration)
	st, m := api.call("POST", "/revisions?message="+url.QueryEscape(message), active.configuration, `If-Match: "`+strconv.Itoa(active.id)+`"`)
	id, _ := m["id"].(float64)
	if st != 201 || id == 0 {
		t.Fatalf("POST /revisions %q: %d %v", message, st, m)
	}
	return int(id)
}

// upgradeApply applies a revision, confirms it when it waits for that, and waits until the gateway has applied it.
func upgradeApply(t *testing.T, api *apiClient, id int) {
	t.Helper()
	st, m := api.call("POST", "/revisions/"+strconv.Itoa(id)+"/apply", nil)
	if st != 200 {
		t.Fatalf("apply revision %d: %d %v", id, st, m)
	}
	if m["status"] == "pending_confirm" {
		if st, m := api.call("POST", "/revisions/"+strconv.Itoa(id)+"/confirm", nil); st != 200 {
			t.Fatalf("confirm revision %d: %d %v", id, st, m)
		}
	}
	waitFor(t, 3*time.Minute, fmt.Sprintf("revision %d to be applied", id), func() bool {
		st, m := api.call("GET", "/state", nil)
		la, _ := m["last_apply"].(map[string]any)
		return st == 200 && m["active_revision"] == float64(id) && la != nil && la["revision"] == float64(id) && la["result"] == "ok"
	})
}

type upgradeRevisionWithConfiguration struct {
	id            int
	configuration map[string]any
}

// upgradeActive returns the active revision with its configuration.
func upgradeActive(t *testing.T, api *apiClient) upgradeRevisionWithConfiguration {
	t.Helper()
	st, m := api.call("GET", "/revisions/active", nil)
	id, _ := m["id"].(float64)
	cfg, _ := m["configuration"].(map[string]any)
	if st != 200 || id == 0 || cfg == nil {
		t.Fatalf("GET /revisions/active: %d %v", st, m)
	}
	return upgradeRevisionWithConfiguration{id: int(id), configuration: cfg}
}

// upgradeRevisions returns the revision history as both releases serve it: the fields of the revision of the previous release's spec
// (a newer release may add fields; those are not part of the history).
func upgradeRevisions(t *testing.T, api *apiClient) []map[string]any {
	t.Helper()
	st, m := api.call("GET", "/revisions?limit=100", nil)
	items, _ := m["items"].([]any)
	if st != 200 || len(items) == 0 {
		t.Fatalf("GET /revisions: %d %v", st, m)
	}
	var out []map[string]any
	for _, it := range items {
		r, _ := it.(map[string]any)
		p := map[string]any{}
		for _, k := range []string{"id", "status", "base", "message", "schema_version", "created_at", "created_by", "applied_at", "confirmed_at", "last_known_good"} {
			if v, ok := r[k]; ok {
				p[k] = v
			}
		}
		out = append(out, p)
	}
	return out
}

// upgradeLeases waits until the API lists a lease of every MAC (it reads them from Kea by polling) and returns, per MAC, the fields of
// the lease of the previous release's spec.
func upgradeLeases(t *testing.T, api *apiClient, macs []string) map[string]map[string]any {
	t.Helper()
	var got map[string]map[string]any
	var last map[string]any
	waitFor(t, 90*time.Second, "the leases of the devices in GET /networks/{id}/leases", func() bool {
		var st int
		st, last = api.call("GET", "/networks/"+upgradeLAN+"/leases", nil)
		if st != 200 {
			return false
		}
		got = map[string]map[string]any{}
		items, _ := last["items"].([]any)
		for _, it := range items {
			l, _ := it.(map[string]any)
			mac, _ := l["mac"].(string)
			p := map[string]any{}
			for _, k := range []string{"ip", "mac", "hostname", "expires_at"} {
				if v, ok := l[k]; ok {
					p[k] = v
				}
			}
			got[strings.ToLower(mac)] = p
		}
		for _, mac := range macs {
			if got[mac] == nil {
				return false
			}
		}
		return true
	})
	for mac := range got {
		if !slices.Contains(macs, mac) {
			delete(got, mac)
		}
	}
	return got
}

// keaLeasesOf returns the leases of the addresses in Kea's lease files.
func keaLeasesOf(t *testing.T, must func(string) string, addrs ...string) map[string]appliance.KeaLease {
	t.Helper()
	all, err := appliance.ParseKeaLeases(must(appliance.KeaLeaseFiles))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]appliance.KeaLease{}
	for _, a := range addrs {
		l, ok := all[a]
		if !ok {
			t.Fatalf("Kea's lease files have no lease of %s: %v", a, all)
		}
		out[a] = l
	}
	return out
}

// upgradeCA returns the sha256 of the test CA certificate as GET /tls/ca serves it (a PEM file, not JSON).
func upgradeCA(t *testing.T, must func(string) string, token string) string {
	t.Helper()
	const pem = upgradeDir + "/test-ca.pem"
	must("curl -fsk -m 30 -H 'Authorization: Bearer " + token + "' https://" + appliance.GatewayMgmt + ":8443/api/v1/tls/ca | sudo tee " + pem + " >/dev/null")
	must("grep -q 'BEGIN CERTIFICATE' " + pem)
	return must("sha256sum < " + pem)
}

// execInterfaces returns the interfaces the executor's state file names (sorted).
func execInterfaces(t *testing.T, must func(string) string) []string {
	t.Helper()
	var s struct {
		Interfaces []string `json:"interfaces"`
	}
	raw := must("sudo cat /var/lib/chaosgw/exec/state.json")
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("the executor's state file: %v\n%s", err, raw)
	}
	sort.Strings(s.Interfaces)
	return s.Interfaces
}

// storeVersions returns the top-level schema_version (the store's) of config.json and of every JSON file of revisions/ (the revision
// and status files), each with the suffix (".bak-v1" for the backups of a migration, "" for the files themselves), keyed by its path
// below /var/lib/chaosgw/state.
func storeVersions(t *testing.T, must func(string) string, suffix string) map[string]int {
	t.Helper()
	const script = `import glob, json, os, sys
d, s = "/var/lib/chaosgw/state", sys.argv[1]
for f in glob.glob(os.path.join(d, "config.json" + s)) + sorted(glob.glob(os.path.join(d, "revisions", "*.json" + s))):
    print(os.path.relpath(f, d), json.load(open(f))["schema_version"])
`
	out := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(must("sudo python3 -c '"+script+"' '"+suffix+"'")), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		v, err := strconv.Atoi(f[1])
		if err != nil {
			t.Fatalf("the store schema version of %s: %q", f[0], f[1])
		}
		out[f[0]] = v
	}
	if len(out) == 0 {
		t.Fatalf("the store has no file config.json%s", suffix)
	}
	return out
}

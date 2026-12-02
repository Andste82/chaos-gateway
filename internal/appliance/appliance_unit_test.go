package appliance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

// throwawayKey is a freshly generated PGP key for M5b-03's tests: a self-contained GNUPGHOME, so
// nothing touches the real one, and never persisted to disk outside t.TempDir().
type throwawayKey struct {
	home, email string
}

func newThrowawayKey(t *testing.T) *throwawayKey {
	t.Helper()
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg is not installed")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "gpg-agent.conf"), []byte("allow-loopback-pinentry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := &throwawayKey{home: home, email: "chaosgw-test@example.com"}
	k.run(t, "--quick-generate-key", k.email, "default", "default", "never")
	return k
}

func (k *throwawayKey) run(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("gpg", append([]string{"--batch", "--pinentry-mode", "loopback", "--passphrase", ""}, args...)...)
	cmd.Env = append(os.Environ(), "GNUPGHOME="+k.home)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			t.Fatalf("gpg %v: %v\n%s", args, err, ee.Stderr)
		}
		t.Fatalf("gpg %v: %v", args, err)
	}
	return out
}

// publicKeyring exports this key's public part, in the binary format gpgv's --keyring expects.
func (k *throwawayKey) publicKeyring(t *testing.T) []byte {
	t.Helper()
	return k.run(t, "--export", k.email)
}

// sign produces a detached, binary PGP signature of data.
func (k *throwawayKey) sign(t *testing.T, data []byte) []byte {
	t.Helper()
	in := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		t.Fatal(err)
	}
	k.run(t, "--detach-sign", in)
	sig, err := os.ReadFile(in + ".sig")
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func TestParseSums(t *testing.T) {
	h := strings.Repeat("a", 64)
	got := ParseSums(h + " *ubuntu-24.04-server-cloudimg-amd64.img\n" + strings.Repeat("b", 64) + "  other.img\nnot a line\n" + "short *x\n")
	if got["ubuntu-24.04-server-cloudimg-amd64.img"] != h || got["other.img"] != strings.Repeat("b", 64) || len(got) != 2 {
		t.Errorf("%v", got)
	}
}

func TestTheReleasesAreTheOnesOfThePlan(t *testing.T) {
	for _, name := range []string{"24.04", "26.04"} {
		r, ok := Releases[name]
		if !ok || r.File != "ubuntu-"+name+"-server-cloudimg-amd64.img" || !strings.HasSuffix(r.BaseURL, "/"+name+"/release/") || !strings.HasPrefix(r.BaseURL, "https://") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func sumsOf(sum [32]byte) []byte { return []byte(hex.EncodeToString(sum[:]) + " *img.img\n") }

// fakeMirror serves a signed SHA256SUMS (M5b-03): a throwaway key signs it, and verifyKeyring is
// pointed at that key's public part for the test's duration, so Fetch's real signature check runs
// against something other than the real Ubuntu key.
func fakeMirror(t *testing.T, content string) (*httptest.Server, *atomic.Int32, Release, *throwawayKey) {
	t.Helper()
	key := newThrowawayKey(t)
	saved := verifyKeyring
	verifyKeyring = key.publicKeyring(t)
	t.Cleanup(func() { verifyKeyring = saved })

	sum := sha256.Sum256([]byte(content))
	var downloads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(sumsOf(sum))
	})
	mux.HandleFunc("/SHA256SUMS.gpg", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(key.sign(t, sumsOf(sum)))
	})
	mux.HandleFunc("/img.img", func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		_, _ = w.Write([]byte(content))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, &downloads, Release{Name: "t", BaseURL: ts.URL + "/", File: "img.img"}, key
}

func TestFetchDownloadsVerifiesAndCaches(t *testing.T) {
	ts, downloads, rel, _ := fakeMirror(t, "the image")
	dir := t.TempDir()
	p, err := Fetch(context.Background(), ts.Client(), dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "the image" {
		t.Errorf("%q", b)
	}
	// a second call uses the cache
	if _, err := Fetch(context.Background(), ts.Client(), dir, rel); err != nil || downloads.Load() != 1 {
		t.Errorf("%v, %d downloads", err, downloads.Load())
	}
	// a corrupted cache file is downloaded again
	if err := os.WriteFile(p, []byte("damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Fetch(context.Background(), ts.Client(), dir, rel); err != nil || downloads.Load() != 2 {
		t.Errorf("%v, %d downloads", err, downloads.Load())
	}
	if b, _ := os.ReadFile(p); string(b) != "the image" {
		t.Errorf("%q", b)
	}
}

func TestFetchRefusesAWrongChecksumAndKeepsNothing(t *testing.T) {
	ts, _, rel, key := fakeMirror(t, "the image")
	// the mirror serves other bytes than the sums promise, correctly signed (the signature itself
	// is valid here - M5b-03's own checks are covered separately, this is the pre-existing
	// checksum-mismatch case)
	mux := http.NewServeMux()
	mux.HandleFunc("/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte("something else"))
		_, _ = w.Write(sumsOf(sum))
	})
	mux.HandleFunc("/SHA256SUMS.gpg", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte("something else"))
		_, _ = w.Write(key.sign(t, sumsOf(sum)))
	})
	mux.HandleFunc("/img.img", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("the image")) })
	bad := httptest.NewServer(mux)
	defer bad.Close()
	_ = ts
	rel.BaseURL = bad.URL + "/"
	dir := t.TempDir()
	if _, err := Fetch(context.Background(), bad.Client(), dir, rel); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("%v", err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("files stay after a failed download: %v", ents)
	}
	// an image the sums do not list
	rel.File = "missing.img"
	if _, err := Fetch(context.Background(), bad.Client(), dir, rel); err == nil || !strings.Contains(err.Error(), "does not list") {
		t.Errorf("%v", err)
	}
}

// M5b-03 test: SHA256SUMS is only trusted once gpgv confirms a signature from the configured
// keyring - a self-consistent but unsigned (or wrongly signed) checksum file is refused, even
// though it still matches the image byte for byte.
func TestFetchRefusesSHA256SUMSWithoutAValidSignature(t *testing.T) {
	ts, _, rel, _ := fakeMirror(t, "the image")
	dir := t.TempDir()

	other := newThrowawayKey(t) // signs with a key verifyKeyring does not trust
	mux := http.NewServeMux()
	mux.HandleFunc("/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte("the image"))
		_, _ = w.Write(sumsOf(sum))
	})
	mux.HandleFunc("/SHA256SUMS.gpg", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte("the image"))
		_, _ = w.Write(other.sign(t, sumsOf(sum)))
	})
	mux.HandleFunc("/img.img", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("the image")) })
	wrongKey := httptest.NewServer(mux)
	defer wrongKey.Close()
	rel.BaseURL = wrongKey.URL + "/"
	if _, err := Fetch(context.Background(), wrongKey.Client(), dir, rel); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("a checksum file signed by an untrusted key: %v", err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("files stay after a failed signature check: %v", ents)
	}

	// the baseline: the same content, correctly signed by the trusted key, passes (pins that the
	// failure above is really about the signature, not some other difference)
	rel.BaseURL = ts.URL + "/"
	if _, err := Fetch(context.Background(), ts.Client(), dir, rel); err != nil {
		t.Fatalf("correctly signed SHA256SUMS was refused: %v", err)
	}
}

func TestTheSeedDocumentsAreValidCloudInit(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.Authorized)); err != nil {
		t.Fatalf("the authorized_keys line: %v", err)
	}
	s := Seed{Hostname: "gw-test", SSHPublicKey: key.Authorized}
	if !strings.HasPrefix(s.UserData(), "#cloud-config\n") {
		t.Error("user-data lacks the #cloud-config header")
	}
	var ud struct {
		Hostname string `yaml:"hostname"`
		Users    []struct {
			Name string   `yaml:"name"`
			Sudo string   `yaml:"sudo"`
			Keys []string `yaml:"ssh_authorized_keys"`
		} `yaml:"users"`
		SSHPwauth bool `yaml:"ssh_pwauth"`
	}
	if err := yaml.Unmarshal([]byte(s.UserData()), &ud); err != nil {
		t.Fatal(err)
	}
	if ud.Hostname != "gw-test" || len(ud.Users) != 1 || ud.Users[0].Name != GuestUser || ud.Users[0].Keys[0] != key.Authorized || ud.SSHPwauth {
		t.Errorf("%+v", ud)
	}
	if !strings.Contains(s.MetaData(), "instance-id: gw-test") {
		t.Errorf("%s", s.MetaData())
	}
}

type netplan struct {
	Version   int `yaml:"version"`
	Ethernets map[string]struct {
		Match struct {
			MAC string `yaml:"macaddress"`
		} `yaml:"match"`
		SetName   string                     `yaml:"set-name"`
		Addresses []string                   `yaml:"addresses"`
		Routes    []struct{ To, Via string } `yaml:"routes"`
		DHCP4     bool                       `yaml:"dhcp4"`
	} `yaml:"ethernets"`
}

func TestTheNetworkConfigIsNetplanForTheThreePortTopology(t *testing.T) {
	var np netplan
	if err := yaml.Unmarshal([]byte(Seed{}.NetworkConfig()), &np); err != nil {
		t.Fatal(err)
	}
	if np.Version != 2 || len(np.Ethernets) != 3 {
		t.Fatalf("%+v", np)
	}
	wan, lan, mgmt := np.Ethernets["wan0"], np.Ethernets["lan0"], np.Ethernets["mgmt0"]
	if wan.Match.MAC != MACs.Uplink || len(wan.Addresses) != 1 || wan.Addresses[0] != GatewayUp+"/24" || len(wan.Routes) != 0 {
		t.Errorf("wan0 %+v", wan)
	}
	// the test port has no address: Chaos Gateway owns it
	if lan.Match.MAC != MACs.LAN || len(lan.Addresses) != 0 || lan.DHCP4 {
		t.Errorf("lan0 %+v", lan)
	}
	// the management interface carries the default route of the main table, as on a real host
	if mgmt.Match.MAC != MACs.Mgmt || mgmt.Addresses[0] != GatewayMgmt+"/24" || len(mgmt.Routes) != 1 || mgmt.Routes[0].Via != HostMgmt {
		t.Errorf("mgmt0 %+v", mgmt)
	}
}

func TestTheTwoPortNetworkConfigPutsManagementBehindTheUplink(t *testing.T) {
	var np netplan
	if err := yaml.Unmarshal([]byte(Seed{TwoPorts: true}.NetworkConfig()), &np); err != nil {
		t.Fatal(err)
	}
	if len(np.Ethernets) != 2 || np.Ethernets["mgmt0"].Match.MAC != "" {
		t.Fatalf("%+v", np)
	}
	wan := np.Ethernets["wan0"]
	if strings.Join(wan.Addresses, ",") != GatewayUp+"/24,"+GatewayMgmt+"/24" || len(wan.Routes) != 1 || wan.Routes[0].Via != HostMgmt {
		t.Errorf("%+v", wan)
	}
}

func TestTheSeedImageIsBuiltFromTheDocuments(t *testing.T) {
	if !have("cloud-localds") && !have("genisoimage") {
		_, err := WriteSeed(context.Background(), t.TempDir(), Seed{})
		if err == nil || !strings.Contains(err.Error(), "cloud-localds") {
			t.Errorf("without a tool the error names the packages: %v", err)
		}
		return
	}
	dir := t.TempDir()
	iso, err := WriteSeed(context.Background(), dir, Seed{Hostname: "x", SSHPublicKey: "ssh-ed25519 AAAA"})
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(iso); err != nil || fi.Size() == 0 {
		t.Errorf("%v", err)
	}
	for _, f := range []string{"user-data", "meta-data", "network-config"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
}

func TestQEMUArgs(t *testing.T) {
	nics := []NIC{{Tap: "ap-t0", MAC: MACs.Uplink}, {Tap: "ap-t1", MAC: MACs.LAN}, {Tap: "ap-t2", MAC: MACs.Mgmt}}
	args := strings.Join(QEMUArgs(VMConfig{Disk: "/d.qcow2", Seed: "/s.iso", NICs: nics, SerialLog: "/s.log", KVM: true}), " ")
	for _, want := range []string{"-accel kvm", "-cpu host", "-m 2048", "file=/d.qcow2,if=virtio,format=qcow2", "file=/s.iso", "media=cdrom",
		"-serial file:/s.log", "tap,id=net0,ifname=ap-t0,script=no,downscript=no", "virtio-net-pci,netdev=net2,mac=" + MACs.Mgmt, "-nographic"} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in\n%s", want, args)
		}
	}
	if strings.Count(args, "virtio-net-pci") != 3 {
		t.Errorf("%s", args)
	}
	tcg := strings.Join(QEMUArgs(VMConfig{Disk: "/d", Seed: "/s", SerialLog: "/l"}), " ")
	if !strings.Contains(tcg, "-accel tcg") || strings.Contains(tcg, "kvm") {
		t.Errorf("%s", tcg)
	}
}

// M28 (plan §4.4): the arm64 appliance machine is a `virt` machine with the UEFI firmware, emulated, with the same NICs and drives.
func TestTheARM64MachineIsAnEmulatedVirtMachineWithUEFI(t *testing.T) {
	nics := []NIC{{Tap: "ap-t0", MAC: MACs.Uplink}, {Tap: "ap-t1", MAC: MACs.LAN}}
	args := strings.Join(QEMUArgs(VMConfig{Disk: "/d.qcow2", Seed: "/s.iso", NICs: nics, SerialLog: "/s.log", Arch: "arm64"}), " ")
	for _, want := range []string{"-machine virt", "-bios " + AAVMF, "-accel tcg", "-cpu max", "file=/d.qcow2,if=virtio,format=qcow2", "virtio-net-pci,netdev=net1,mac=" + MACs.LAN, "-nographic"} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in\n%s", want, args)
		}
	}
	if strings.Contains(args, "q35") {
		t.Errorf("an arm64 machine is no q35 machine:\n%s", args)
	}
	if fw := strings.Join(QEMUArgs(VMConfig{Disk: "/d", Seed: "/s", SerialLog: "/l", Arch: "arm64", Firmware: "/fw.fd"}), " "); !strings.Contains(fw, "-bios /fw.fd") {
		t.Errorf("the firmware of the config is not used: %s", fw)
	}
	if QEMUBinary("arm64") != "qemu-system-aarch64" || QEMUBinary("amd64") != "qemu-system-x86_64" || QEMUBinary("") != "qemu-system-x86_64" {
		t.Error("the emulator of an architecture")
	}
}

func TestTheReleasesOfARM64AreTheSameReleasesAsTheirOwnImages(t *testing.T) {
	for _, arch := range []string{"", "amd64", "arm64"} {
		rs, err := ReleasesFor(arch)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"24.04", "26.04"} {
			r, ok := rs[name]
			want := arch
			if want == "" {
				want = "amd64"
			}
			if !ok || r.Arch != want || r.File != "ubuntu-"+name+"-server-cloudimg-"+want+".img" || !strings.HasSuffix(r.BaseURL, "/"+name+"/release/") {
				t.Errorf("%s %s: %+v", arch, name, r)
			}
		}
	}
	if _, err := ReleasesFor("riscv64"); err == nil {
		t.Error("an unknown architecture is accepted")
	}
}

func TestThePlanBuildsTheThreePortTopologyAndTearsItDownInReverse(t *testing.T) {
	top := Topology{Prefix: "ap1"}
	if err := top.Validate(); err != nil {
		t.Fatal(err)
	}
	p := top.Plan()
	all := strings.Join(cmdStrings(p.Setup), "\n")
	for _, want := range []string{
		"ip link add ap1-up type bridge", "ip link add ap1-lan type bridge", "ip link add ap1-mg type bridge",
		"ip tuntap add dev ap1-t0 mode tap", "ip link set ap1-t1 master ap1-lan", "ip link set ap1-t2 master ap1-mg",
		"ip netns add ap1-server", "ip -n ap1-server addr add " + ServerAddr + "/24 dev eth0",
		"ip netns add ap1-client", "ip -n ap1-client link set eth0 address " + ClientMAC, "ip -n ap1-client route add default via " + GatewayLAN,
		"ip addr add " + HostMgmt + "/24 dev ap1-mg",
		"iptables -t nat -A POSTROUTING -s " + MgmtNetwork,
		"iptables -I FORWARD -i ap1-up -j ACCEPT",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("the setup lacks %q", want)
		}
	}
	if n := len(top.NICs()); n != 3 {
		t.Errorf("%d NICs", n)
	}
	// every object that is created is removed, the last created first
	down := cmdStrings(p.Teardown)
	if len(down) == 0 || !strings.HasPrefix(down[0], "iptables -t nat -D POSTROUTING") {
		t.Errorf("the teardown starts with %v", down)
	}
	idx := func(list []string, s string) int {
		for i, l := range list {
			if l == s {
				return i
			}
		}
		return -1
	}
	if idx(down, "ip link del ap1-vs") > idx(down, "ip netns del ap1-server") || idx(down, "ip link del ap1-vs") < 0 {
		t.Errorf("the veth goes before its namespace: %v", down)
	}
	for _, br := range []string{"ap1-up", "ap1-lan", "ap1-mg"} {
		if idx(down, "ip link del "+br) < 0 {
			t.Errorf("bridge %s is not removed", br)
		}
	}
}

func TestTheTwoPortPlanHasNoManagementBridge(t *testing.T) {
	top := Topology{Prefix: "ap2", TwoPorts: true}
	p := top.Plan()
	all := strings.Join(cmdStrings(p.Setup), "\n")
	if strings.Contains(all, "ap2-mg") || strings.Contains(all, "ap2-t2") {
		t.Errorf("a management bridge in the two-port topology:\n%s", all)
	}
	// the host's management address is on the uplink bridge
	if !strings.Contains(all, "ip addr add "+HostMgmt+"/24 dev ap2-up") {
		t.Errorf("%s", all)
	}
	if n := len(top.NICs()); n != 2 {
		t.Errorf("%d NICs", n)
	}
}

// The second client of the upgrade test (issue #179) is a device on the test network's bridge with a MAC of its own and no address
// and no route, which it gets from its lease; a topology without it has no such namespace.
func TestTheSecondClientIsADeviceOnTheTestNetworkWithoutAnAddress(t *testing.T) {
	top := Topology{Prefix: "ap3", SecondClient: true}
	if err := top.Validate(); err != nil {
		t.Fatal(err)
	}
	p := top.Plan()
	setup := cmdStrings(p.Setup)
	all := strings.Join(setup, "\n")
	for _, want := range []string{
		"ip netns add ap3-client2", "ip link add ap3-vd type veth peer name ap3-vd1", "ip link set ap3-vd1 netns ap3-client2",
		"ip -n ap3-client2 link set eth0 address " + Client2MAC, "ip -n ap3-client2 link set eth0 up", "ip link set ap3-vd master ap3-lan",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("the setup lacks %q:\n%s", want, all)
		}
	}
	for _, c := range setup {
		if strings.HasPrefix(c, "ip -n ap3-client2 addr add") || strings.HasPrefix(c, "ip -n ap3-client2 route add") {
			t.Errorf("the second client gets an address or a route from the setup: %s", c)
		}
	}
	if Client2MAC == ClientMAC {
		t.Error("the two clients have the same MAC")
	}
	down := strings.Join(cmdStrings(p.Teardown), "\n")
	for _, want := range []string{"ip netns del ap3-client2", "ip link del ap3-vd"} {
		if !strings.Contains(down, want) {
			t.Errorf("the teardown lacks %q", want)
		}
	}
	if without := strings.Join(cmdStrings(Topology{Prefix: "ap3"}.Plan().Setup), "\n"); strings.Contains(without, "client2") {
		t.Errorf("a topology without the second client makes it:\n%s", without)
	}
}

// The upgrade test compares the leases in Kea's lease files before and after an update (issue #179): the lease of an address is
// its last line across the files in the order Kea loads them, a renewal is a later line with a later expiry, the files the cleanup
// leaves start with their own header, and a column Kea adds later (pool_id) moves nothing.
func TestTheLeaseOfAnAddressIsItsLastLineInKeasLeaseFiles(t *testing.T) {
	text := `address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state,user_context
10.10.0.100,02:00:00:00:10:10,,3600,1700003600,1,0,0,dev-a,0,
10.10.0.101,02:00:00:00:10:11,,3600,1700003700,1,0,0,dev-b,0,
address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state,user_context,pool_id
10.10.0.100,02:00:00:00:10:10,,3600,1700005400,1,0,0,dev-a,0,,0
`
	leases, err := ParseKeaLeases(text)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := leases["10.10.0.100"], (KeaLease{Address: "10.10.0.100", HWAddr: "02:00:00:00:10:10", Hostname: "dev-a", ValidLifetime: 3600, Expire: 1700005400}); got != want {
		t.Errorf("the renewed lease is %+v, want %+v", got, want)
	}
	if got := leases["10.10.0.101"]; got.HWAddr != "02:00:00:00:10:11" || got.Expire != 1700003700 || got.Hostname != "dev-b" {
		t.Errorf("the lease that was not renewed is %+v", got)
	}
	if len(leases) != 2 {
		t.Errorf("%d leases: %v", len(leases), leases)
	}
	for name, bad := range map[string]string{
		"a lease before the header":      "10.10.0.100,02:00:00:00:10:10,,3600,1700003600,1,0,0,dev-a,0,\n",
		"a header without the expiry":    "address,hwaddr,valid_lifetime,hostname\n",
		"a line shorter than its header": "address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state,user_context\n10.10.0.100,02:00:00:00:10:10\n",
		"an expiry that is not a number": "address,hwaddr,client_id,valid_lifetime,expire,subnet_id,fqdn_fwd,fqdn_rev,hostname,state,user_context\n10.10.0.100,02:00:00:00:10:10,,3600,soon,1,0,0,dev-a,0,\n",
	} {
		if _, err := ParseKeaLeases(bad); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestNamesStayWithinTheKernelLimit(t *testing.T) {
	if err := (Topology{Prefix: "a-very-long-prefix"}).Validate(); err == nil {
		t.Error("a name longer than 15 characters is accepted")
	}
	if err := (Topology{}).Validate(); err == nil {
		t.Error("an empty prefix is accepted")
	}
}

func cmdStrings(cs []Cmd) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.String()
	}
	return out
}

func TestHostCommandsGetSudoOnlyWhenNotRoot(t *testing.T) {
	h := Host{Sudo: []string{"sudo", "-n"}}
	if got := h.argv(Cmd{"ip", "link"}); strings.Join(got, " ") != "sudo -n ip link" {
		t.Errorf("%v", got)
	}
	h = Host{Sudo: []string{}}
	if got := h.argv(Cmd{"ip", "link"}); strings.Join(got, " ") != "ip link" {
		t.Errorf("%v", got)
	}
}

func TestShellQuoting(t *testing.T) {
	if got := shq(`it's a "path"`); got != `'it'\''s a "path"'` {
		t.Errorf("%s", got)
	}
}

// The emulated arm64 machine boots for up to 45 minutes (M28): the budget of the whole run must be longer than the wait for the boot,
// or the run ends by its context before the boot has timed out, and it must fit into the test timeout of the weekly job.
func TestTheBudgetOfAnEmulatedRunCoversItsBootAndFitsTheWeeklyJob(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		for _, kvm := range []bool{true, false} {
			if boot, budget := BootWait(arch, kvm), SmokeBudget(arch); budget < boot+15*time.Minute {
				t.Errorf("%s (kvm %v): the budget %v leaves less than 15 minutes after the boot wait %v", arch, kvm, budget, boot)
			}
		}
	}
	if b := SmokeBudget("arm64"); b >= 320*time.Minute {
		t.Errorf("the arm64 budget %v does not fit the 320 minutes of the weekly job", b)
	}
}

// The level 2 upgrade test takes the store schema versions from the files of the previous release and from the build: an update
// from an older version migrates, one between releases of one version does not (after 1.1.0 is the previous release and the next
// release keeps version 2, the test must still run), and files of mixed or newer versions stop it.
func TestPreviousStoreVersionDecidesWhetherTheUpdateMigrates(t *testing.T) {
	files := func(v int) map[string]int {
		return map[string]int{"config.json": v, "revisions/000001.json": v, "revisions/000001.status.json": v}
	}
	for _, c := range []struct {
		files            map[string]int
		current, version int
		migrates         bool
	}{
		{files(1), 2, 1, true},
		{files(2), 2, 2, false},
		{files(2), 3, 2, true},
		{files(1), 3, 1, true},
	} {
		v, m, err := PreviousStoreVersion(c.files, c.current)
		if err != nil || v != c.version || m != c.migrates {
			t.Errorf("%v with the build's %d: %d %v %v, want %d %v", c.files, c.current, v, m, err, c.version, c.migrates)
		}
	}
	mixed := files(1)
	mixed["revisions/000002.json"] = 2
	for name, c := range map[string]struct {
		files   map[string]int
		current int
	}{
		"mixed": {mixed, 2}, "newer": {files(3), 2}, "none": {map[string]int{}, 2}, "no version": {files(0), 2},
	} {
		if _, _, err := PreviousStoreVersion(c.files, c.current); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// The level 2 upgrade test checks the leases of its devices until its end, and they never renew them: the lease time of its lab
// outlasts the test, also an emulated run that takes twice as long, so that Kea does not reclaim a lease before the last check.
func TestTheLeasesOfTheUpgradeTestOutlastTheTest(t *testing.T) {
	if UpgradeTestLeaseTime < 2*UpgradeTestTimeout || UpgradeTestLeaseTime%time.Hour != 0 {
		t.Errorf("the upgrade test's leases last %v, the test up to %v: a lease must outlast the test (and be whole hours, as the lab writes it)", UpgradeTestLeaseTime, UpgradeTestTimeout)
	}
}

// The level 2 upgrade test installs the previous release on one Ubuntu release as the README and the installation guide give it,
// without --version (the tag latest, which most installations run and whose update takes another branch of update.sh), and on the
// others pinned; latest only when it is the previous release, else that run would install another one.
func TestTheUpgradeTestInstallsThePreviousReleaseAsLatestOnOneUbuntuReleaseAndPinnedOnTheOthers(t *testing.T) {
	if _, ok := Releases[UpgradeLatestOn]; !ok {
		t.Fatalf("UpgradeLatestOn %q is no release of the tests", UpgradeLatestOn)
	}
	pinnedOn := 0
	for name := range Releases {
		u := UpgradeInstallFor(name, "1.0.0", "v1.0.0")
		if name == UpgradeLatestOn {
			if !u.Latest || u.Tag != "latest" || u.Image() != ReleaseImage+":latest" || u.UpdateTag() != "latest" || u.UpdateArgs() != "--no-pull" || u.Note != "" {
				t.Errorf("%s: %+v, want the tag latest updated by a plain update.sh", name, u)
			}
			if u.Command != ReleaseInstallCommand("") || strings.Contains(u.Command, "--version") {
				t.Errorf("%s installs with %q, want the documented command without --version", name, u.Command)
			}
			continue
		}
		pinnedOn++
		if u.Latest || u.Tag != "1.0.0" || u.Image() != ReleaseImage+":1.0.0" || u.UpdateTag() != UnderTest || u.UpdateArgs() != "--no-pull --version "+UnderTest || u.Note != "" {
			t.Errorf("%s: %+v, want pinned to 1.0.0", name, u)
		}
		if u.Command != ReleaseInstallCommand("1.0.0") || !strings.Contains(u.Command, "/releases/download/v1.0.0/install.sh") || !strings.Contains(u.Command, "--version 1.0.0 ") {
			t.Errorf("%s installs with %q", name, u.Command)
		}
	}
	if pinnedOn == 0 {
		t.Error("no Ubuntu release of the tests installs the previous release pinned")
	}
	// latest is not the previous release (an update from an older release, a candidate, the newest release unknown): pinned, and why
	for _, c := range []struct{ previous, newest string }{{"1.0.0", "v1.1.0"}, {"1.1.0-rc.1", "v1.0.0"}, {"1.0.0", ""}} {
		u := UpgradeInstallFor(UpgradeLatestOn, c.previous, c.newest)
		if u.Latest || u.Tag != c.previous || u.Command != ReleaseInstallCommand(c.previous) || !strings.Contains(u.Note, "not v"+c.previous) {
			t.Errorf("previous %s, newest %q: %+v, want pinned with a note", c.previous, c.newest, u)
		}
	}
	// the command of latest is the one the README and the installation guide give
	for _, doc := range []string{"README.md", "docs/install.md"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(doc)))
		if err != nil {
			t.Fatal(err)
		}
		if want := ReleaseInstallCommand(""); !strings.Contains(string(raw), want) {
			t.Errorf("%s does not give the installation %q of the upgrade test", doc, want)
		}
	}
}

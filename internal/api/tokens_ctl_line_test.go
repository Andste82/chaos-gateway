//go:build !testbed

package api_test

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These two tests build chaosctl with go. They are level 0 tests and not built with the tag testbed: the guest of the VM job
// (level 1b) runs test binaries that the host built and has no Go to build with, and its runner fails a run on any skip
// (CI run 46908021276). The level 0 job runs them.

// #169 acceptance "use it right away with chaosctl": the export line of the web app's token dialog, in the format
// that web/src/lib/tokens.test.ts pins ("sets the variables chaosctl reads in exactly this line"), run by sh in front of
// the real chaosctl binary with an environment of PATH and HOME only, then the dialog's curl line in the same shell.
func TestTheChaosctlLineOfTheTokenDialogRunsAsWritten(t *testing.T) {
	g := ready(t)
	bin := buildChaosctl(t)
	value := g.mustTokenOf("overlays")
	env := fmt.Sprintf("export CHAOSGW_URL='%s' CHAOSGW_TOKEN='%s'", g.ts.URL, value)
	const curl = `curl -H "Authorization: Bearer $CHAOSGW_TOKEN" "$CHAOSGW_URL/api/v1/auth/session"`
	run := func(script string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"PATH=" + filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(env + "\nchaosctl overlay list"); err != nil || !strings.HasPrefix(out, "ID") {
		t.Fatalf("the export line with chaosctl: %v\n%s", err, out)
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl on the PATH: the curl half is not run")
	}
	if out, err := run(env + "\n" + curl + " | grep -F '\"kind\":\"token\"'"); err != nil || !strings.Contains(out, `"scope":"overlays"`) {
		t.Fatalf("the curl line: %v\n%s", err, out)
	}
}

// #169, the same over https, the way a gateway is normally reached: the API served with the TLS configuration of
// the daemon (its own self-signed certificate), and the export line as the dialog writes it there, with the
// fingerprint of GET /system/certificate pinned (web/src/lib/tokens.test.ts pins the format, TokenResult.test.ts that
// the dialog takes the fingerprint from that answer). Without the pin chaosctl refuses the certificate, so the pin is
// what makes the line work at once.
func TestTheChaosctlLineOfTheTokenDialogPinsTheSelfSignedCertificateOverHTTPS(t *testing.T) {
	g := ready(t)
	bin := buildChaosctl(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no listener: %v", err)
	}
	hs := &http.Server{Handler: g.srv.Handler(), TLSConfig: g.certs.TLSConfig(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = hs.ServeTLS(l, "", "") }()
	t.Cleanup(func() { _ = hs.Close() })
	origin := "https://" + l.Addr().String()

	cert := g.do("GET", "/system/certificate", nil, nil, nil).json(t)
	fp, _ := cert["fingerprint_sha256"].(string)
	if cert["self_signed"] != true || fp == "" {
		t.Fatalf("the gateway's own certificate: %v", cert)
	}
	value := g.mustTokenOf("overlays")
	run := func(script string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"PATH=" + filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	pinned := fmt.Sprintf("export CHAOSGW_URL='%s' CHAOSGW_TOKEN='%s' CHAOSGW_FINGERPRINT='%s'", origin, value, fp)
	if out, err := run(pinned + "\nchaosctl overlay list"); err != nil || !strings.HasPrefix(out, "ID") {
		t.Fatalf("the pinned export line with chaosctl: %v\n%s", err, out)
	}
	// the control: the line without the pin is refused, so the pin above is what made it work
	bare := fmt.Sprintf("export CHAOSGW_URL='%s' CHAOSGW_TOKEN='%s'", origin, value)
	if out, err := run(bare + "\nchaosctl overlay list"); err == nil || strings.HasPrefix(out, "ID") {
		t.Fatalf("chaosctl accepted the self-signed certificate without the pin:\n%s", out)
	}
}

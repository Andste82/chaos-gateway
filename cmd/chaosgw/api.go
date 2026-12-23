package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/Andste82/chaos-gateway/internal/api"
	"github.com/Andste82/chaos-gateway/internal/apply"
	"github.com/Andste82/chaos-gateway/internal/audit"
	"github.com/Andste82/chaos-gateway/internal/auth"
	"github.com/Andste82/chaos-gateway/internal/capturemgr"
	"github.com/Andste82/chaos-gateway/internal/clock"
	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/executor"
	"github.com/Andste82/chaos-gateway/internal/kea"
	"github.com/Andste82/chaos-gateway/internal/preflight"
	"github.com/Andste82/chaos-gateway/internal/secrets"
	"github.com/Andste82/chaos-gateway/internal/store"
	"github.com/Andste82/chaos-gateway/internal/tlsresponder"
	"github.com/Andste82/chaos-gateway/internal/version"
	"github.com/Andste82/chaos-gateway/web"
)

// defaultPort is the port of the UI and the API until the configuration names another.
const defaultPort = 8443

// runAPI is `chaosgw api`: the REST API server (plan §3.1). It is unprivileged: it owns the
// engine, which applies through the executor's socket, and the stores of revisions, secrets, the
// audit log and the credentials. With -health it checks a running server instead.
func runAPI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("chaosgw api", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "/run/chaosgw/exec.sock", "path of the executor's Unix socket")
	execUID := fs.Int("executor-uid", 0, "uid the executor runs as (it must be root or this user)")
	namespace := fs.String("namespace", "", "network namespace to manage (default: the executor's own; for tests)")
	stateDir := fs.String("state-dir", "/var/lib/chaosgw/state", "directory of the revisions")
	secretsDir := fs.String("secrets-dir", "/var/lib/chaosgw/secrets", "directory of the secrets (WireGuard keys, credentials, the HTTPS key)")
	dataDir := fs.String("data-dir", "/var/lib/chaosgw/api", "directory of the audit log and the idempotency keys")
	port := fs.Int("port", defaultPort, "port of the UI and the API when the configuration names none")
	listen := fs.String("listen", "", "listen on exactly this address instead of the management network (development, tests)")
	webDir := fs.String("web-dir", "", "serve the web app from this directory (a build of web/, `make build-web`) instead of the one embedded in the binary")
	poll := fs.Duration("poll-interval", 5*time.Second, "how often WireGuard and routing state are read")
	trafficInterval := fs.Duration("uplink-traffic-interval", 5*time.Second, "how often the uplink's byte counters are read for the overview's traffic chart")
	trafficPeriod := fs.Duration("uplink-traffic-period", 10*time.Minute, "how long the uplink's rates are kept in memory for the overview's traffic chart")
	keaSocket := fs.String("kea-socket", kea.ControlSocket, "Kea's control socket; empty runs without DHCP")
	serviceNS := fs.String("service-ns", "", "name of the service namespace of the gateway services (the DNS proxy); empty runs without one")
	holderPID := fs.String("service-holder-pid-file", "", "file with the PID (as the executor sees it) of the process whose network namespace becomes the service namespace")
	serviceToken := fs.String("service-token-file", "/var/lib/chaosgw/service/token", "where the token of the service containers (Kea's hook) is written; empty creates none")
	serviceCert := fs.String("service-cert-file", "/var/lib/chaosgw/service/api.pem", "where the API's certificate is published for the service containers to verify; empty publishes none")
	tlsCADir := fs.String("tls-ca-dir", "/var/lib/chaosgw/tlsca", "directory of the CAs of the TLS responder (the test CA, downloadable with GET /tls/ca, and the unknown CA, never distributed): made at the start, read by the responder's container; empty runs without")
	keaEventsSocket := fs.String("kea-events-socket", "/run/chaosgw-kea-events/events.sock", "Unix datagram socket chaosgw kea-hook posts lease events to instead of HTTP; empty serves none")
	runRetention := fs.Duration("run-retention", 30*24*time.Hour, "how long the record and the report of an ended run are kept when the active configuration does not set settings.retention.runs (which wins)")
	capturesDir := fs.String("captures-dir", "", "volume of the packet captures, shared with the executor (one directory per capture); empty runs without captures")
	captureQuota := fs.String("capture-quota", "5GiB", "total size of all captures when the configuration names none (settings.retention.captures_quota); the oldest stopped captures are deleted first")
	captureMinFree := fs.Float64("capture-min-free", capturemgr.DefaultMinFreePercent, "percent of free space of the capture volume below which captures stop and new ones are refused")
	confirm := fs.Duration("confirm-timeout", 0, "override the commit-confirm window (tests)")
	health := fs.Bool("health", false, "check a running server (https://127.0.0.1:<port>/api/v1/system/health) and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *execUID < 0 || *port < 1 || *port > 65535 {
		fmt.Fprintln(stderr, "usage: chaosgw api [--socket <path>] [--state-dir <dir>] [--secrets-dir <dir>] [--data-dir <dir>] [--port <n>] [--health]")
		return 2
	}
	quota, ok := domain.ParseByteSize(*captureQuota)
	if !ok || quota <= 0 {
		fmt.Fprintf(stderr, "chaosgw api: --capture-quota %q is not a size such as 5GiB\n", *captureQuota)
		return 2
	}
	if *health {
		return apiHealth(*port, *listen, stdout, stderr)
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := serveAPI(ctx, log, stderr, apiOptions{socket: *socket, execUID: uint32(*execUID), namespace: *namespace, stateDir: *stateDir,
		secretsDir: *secretsDir, dataDir: *dataDir, port: *port, listen: *listen, poll: *poll, confirm: *confirm, webDir: *webDir, keaSocket: *keaSocket, keaEventsSocket: *keaEventsSocket,
		trafficInterval: *trafficInterval, trafficPeriod: *trafficPeriod, runRetention: *runRetention, capturesDir: *capturesDir, captureQuota: quota, captureMinFree: *captureMinFree, serviceToken: *serviceToken, serviceCert: *serviceCert, tlsCADir: *tlsCADir, serviceNS: *serviceNS, holderPIDFile: *holderPID}); err != nil {
		fmt.Fprintf(stderr, "chaosgw api: %v\n", err)
		return 1
	}
	log.Info("the API stopped")
	return 0
}

type apiOptions struct {
	socket          string
	execUID         uint32
	namespace       string
	stateDir        string
	secretsDir      string
	dataDir         string
	port            int
	listen          string
	poll            time.Duration
	trafficInterval time.Duration
	trafficPeriod   time.Duration
	runRetention    time.Duration
	capturesDir     string
	captureQuota    int64
	captureMinFree  float64
	confirm         time.Duration
	webDir          string
	keaSocket       string
	keaEventsSocket string
	serviceToken    string
	serviceCert     string
	tlsCADir        string
	// serviceNS and holderPIDFile configure the service namespace (plan §3.3)
	serviceNS     string
	holderPIDFile string
}

// checkOwnedDirs makes sure the API can write the data directories it owns (the revisions, the audit log and runs, the directory of the
// service token, the CAs of the TLS responder): after a restore as root they belong to root, and the first write would end the
// start with an error of the file system that names no cause. A directory that is not there is left to the code that makes it.
func checkOwnedDirs(o apiOptions) error {
	dirs := []struct{ path, what string }{{o.stateDir, "the revisions"}, {o.dataDir, "the audit log and the runs"}, {o.tlsCADir, "the CAs of the TLS responder"}}
	if o.serviceToken != "" {
		dirs = append(dirs, struct{ path, what string }{filepath.Dir(o.serviceToken), "the token of the service containers"})
	}
	for _, d := range dirs {
		if d.path == "" {
			continue
		}
		fi, err := os.Stat(d.path)
		if err != nil {
			continue
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s (%s) is not a directory", d.path, d.what)
		}
		f, err := os.CreateTemp(d.path, ".write-check-*")
		if err == nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
			continue
		}
		owner := "an owner that cannot be read"
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			owner = fmt.Sprintf("user %d, group %d, mode %04o", st.Uid, st.Gid, fi.Mode().Perm())
		}
		return fmt.Errorf("%s (%s) cannot be written by user %d of this process (it belongs to %s): %w; make the host setup put it right: sudo sh /opt/chaosgw/host-setup.sh --data-only",
			d.path, d.what, os.Geteuid(), owner, err)
	}
	return nil
}

func serveAPI(ctx context.Context, log *slog.Logger, stderr io.Writer, o apiOptions) error {
	if err := checkOwnedDirs(o); err != nil {
		return err
	}
	sec, err := secrets.Open(o.secretsDir)
	if err != nil {
		return err
	}
	au, err := auth.Open(filepath.Join(o.secretsDir, "auth"))
	if err != nil {
		return err
	}
	st, err := store.Open(o.stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	// the audit log keeps its entries as long as the active configuration says (settings.retention.audit, I180-01); the
	// server follows a change with every applied revision
	_, active, _ := st.Active()
	lg, err := openAudit(o.dataDir, audit.WithRetention(api.AuditRetention(active)))
	if err != nil {
		return err
	}
	defer func() { _ = lg.Close() }()
	go lg.Run(ctx)

	ex := executor.NewRedialing(o.socket, executor.DialOptions{Auth: executor.AllowUIDs(o.execUID)})
	defer func() { _ = ex.Close() }()
	var dhcp engine.DHCP
	if o.keaSocket != "" {
		dhcp = &engine.KeaDHCP{Client: &kea.Client{Socket: o.keaSocket}, Base: kea.Config{Script: kea.HookScript}}
	}
	eng, err := engine.New(engineConfig(st, ex, o, sec, log, dhcp))
	if err != nil {
		return err
	}
	// the engine and the observers outlive the signal: the stop order (plan §3.11) removes the overlays through the engine after
	// the listener is closed and stops the observers after the last apply (stopObservers); the deferred Close ends the engine
	// afterwards
	engCtx := context.WithoutCancel(ctx)
	obsCtx, stopObservers := context.WithCancel(engCtx)
	defer stopObservers()
	// the executor may start after us: wait for it
	for {
		err = eng.Start(engCtx)
		if err == nil {
			break
		}
		log.Warn("the engine cannot start yet", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
		if eng, err = engine.New(engineConfig(st, ex, o, sec, log, dhcp)); err != nil {
			return err
		}
	}
	defer eng.Close()
	eng.WatchService(obsCtx, 2*time.Second)
	if err := eng.FollowHost(obsCtx, 500*time.Millisecond); err != nil {
		log.Warn("the host is not followed", "error", err)
	}
	_ = eng.PollWireGuard(obsCtx, o.poll)
	_ = eng.PollRouting(obsCtx, o.poll)
	if err := eng.PollObserved(obsCtx, time.Second); err != nil {
		log.Warn("the observed state is not polled", "error", err)
	}
	if err := eng.FollowNeighbors(obsCtx, 100*time.Millisecond); err != nil {
		log.Warn("the neighbor table is not followed", "error", err)
	}
	if err := eng.FollowConntrack(obsCtx, 100*time.Millisecond); err != nil {
		log.Warn("conntrack is not followed; polling alone", "error", err)
	}
	if o.serviceToken != "" {
		if err := au.EnsureServiceToken(o.serviceToken); err != nil {
			return fmt.Errorf("the service token: %w", err)
		}
	}

	// the two CAs of the TLS responder (plan §2.8): made once, never replaced; its container reads the directory
	if o.tlsCADir != "" {
		if err := tlsresponder.EnsureCAs(o.tlsCADir, time.Now()); err != nil {
			return fmt.Errorf("the CAs of the TLS responder: %w", err)
		}
	}

	ui, err := webUI(o.webDir)
	if err != nil {
		return err
	}
	if ui == nil {
		log.Warn("this binary has no web app (built without the tag webui) and none was given with --web-dir: only the API is served")
	}

	// the certificates of the HTTPS listeners (plan §2.16, M29): the gateway's own, which the service containers verify and
	// which is published to them, and the one the administrator installed, which the other addresses present
	names, ips := certNames(eng)
	certs, err := api.OpenCertificates(filepath.Join(o.secretsDir, "tls"), names, ips, time.Now, log)
	if err != nil {
		return err
	}
	if o.serviceCert != "" {
		if err := api.PublishCertificate(filepath.Join(o.secretsDir, "tls"), o.serviceCert); err != nil {
			return fmt.Errorf("the service certificate: %w", err)
		}
	}

	var report atomic.Pointer[api.PreflightReport]
	go func() { report.Store(buildPreflight()) }()
	srv, err := api.New(api.Config{Engine: eng, Store: st, Auth: au, Audit: lg, Secrets: sec, Exec: ex, Namespace: o.namespace, Log: log,
		StateDir: o.dataDir, BootID: uuid.NewString(), Started: time.Now(), Version: version.Version, Commit: version.Commit, BuildDate: version.Date,
		Preflight: report.Load, ConfirmTimeout: o.confirm, UI: ui, TrafficInterval: o.trafficInterval, TrafficPeriod: o.trafficPeriod, RunRetention: o.runRetention,
		CapturesDir: o.capturesDir, CaptureQuota: o.captureQuota, CaptureMinFree: o.captureMinFree, TLSCADir: o.tlsCADir, Certificates: certs})
	if err != nil {
		return err
	}
	defer func() { _ = srv.Close() }()

	if !au.SetupCompleted() {
		tok, err := au.NewSetupToken()
		if err != nil {
			return err
		}
		// the one place where the token is shown: the container log (plan §2.16)
		fmt.Fprintf(stderr, "\n  First start: finish the setup in the browser (https://<address of this machine>:%d)\n  Setup token: %s\n\n", o.port, tok)
	}
	_, _ = lg.Append(audit.Entry{Actor: audit.Actor{Type: "system", ID: "system"}, Via: "system", Action: "service.start", Detail: version.Version})

	if o.keaEventsSocket != "" {
		go func() {
			if err := srv.ListenKeaEvents(ctx, o.keaEventsSocket); err != nil {
				log.Warn("the Kea events socket is not served", "error", err)
			}
		}()
	}
	b := &api.Binder{
		Addrs:   func() []netip.Addr { return listenAddrs(eng.Snapshot(), au.SetupCompleted(), o.listen) },
		Port:    func() int { return uiPort(eng, o.port, o.listen) },
		Handler: srv.Handler(),
		TLS:     certs.TLSConfig(),
		Log:     log,
	}
	done := make(chan struct{})
	go func() { b.Run(ctx, 2*time.Second); close(done) }()
	log.Info("the API is up", "version", version.Version)
	select {
	case <-ctx.Done():
	case <-eng.Done():
		return fmt.Errorf("the engine stopped")
	}
	// the stop order of plan §3.11: the listener stopped accepting requests; the runs are aborted and the last apply is one
	// without overlays; then the observers stop, and the event bus and the executor connection close (the defers above)
	<-done
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), apiShutdownTimeout)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdown); err != nil {
		log.Warn("the overlays were not removed before the stop (the executor removes everything when it stops)", "error", err)
	}
	stopObservers()
	_, _ = lg.Append(audit.Entry{Actor: audit.Actor{Type: "system", ID: "system"}, Via: "system", Action: "service.stop", Detail: version.Version})
	return nil
}

// apiShutdownTimeout bounds the removal of the overlays at the stop; the container runtime stops the container after its stop
// grace period (30 s in the shipped compose files).
const apiShutdownTimeout = 20 * time.Second

// webUI is the web app to serve: the directory given, else the build embedded in the binary (nil
// when it was built without one).
func webUI(dir string) (fs.FS, error) {
	if dir == "" {
		return web.Dist(), nil
	}
	ui := os.DirFS(dir)
	if err := api.CheckUI(ui); err != nil {
		return nil, fmt.Errorf("--web-dir %s: %w", dir, err)
	}
	return ui, nil
}

// uiPort is the port the configuration names (management.ui_port), else the flag's.
func uiPort(eng *engine.Engine, def int, listen string) int {
	if listen != "" {
		if _, p, err := net.SplitHostPort(listen); err == nil {
			if n, err := strconv.Atoi(p); err == nil && n > 0 {
				return n
			}
		}
	}
	if cfg := eng.Snapshot().Config; cfg != nil && cfg.Management.UiPort != nil && *cfg.Management.UiPort > 0 {
		return *cfg.Management.UiPort
	}
	return def
}

// listenAddrs are the addresses to serve on (plan §2.16): the loopback for the health check, and
// until the setup is finished every address of the host, afterwards the management network's: the
// management interface and the tunnel addresses of WireGuard networks with the role management.
func listenAddrs(snap *engine.Snapshot, setupDone bool, explicit string) []netip.Addr {
	if explicit != "" {
		host, _, err := net.SplitHostPort(explicit)
		if err != nil {
			return nil
		}
		if a, err := netip.ParseAddr(host); err == nil {
			return []netip.Addr{a}
		}
		return nil
	}
	out := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	// the gateway services in the service namespace reach the API on the gateway's end of the pair
	if snap.Service != nil && snap.Service.HostCIDR.IsValid() {
		out = append(out, snap.Service.HostCIDR.Addr())
	}
	// a revision still waiting for confirmation (M5-03: every first-start setup, until the admin
	// confirms it) keeps the broad, pre-setup binding: narrowing down to what it says the
	// management network is, before it is known to be reachable, is exactly the lockout the
	// confirmation window exists to prevent.
	if !setupDone || snap.Pending != nil {
		exclude := api.NetworkInterfaceNames(snap)
		for _, l := range snap.Host.Links {
			if l.Name == "lo" || exclude[l.Name] {
				continue
			}
			for _, p := range l.Addrs {
				if p.Prefix.Addr().Is4() {
					out = append(out, p.Prefix.Addr())
				}
			}
		}
		return out
	}
	if snap.Config == nil {
		return out // set up but nothing active (yet): the loopback only, never the test networks
	}
	if l, ok := snap.Host.Resolve(snap.Config.Management.Interface); ok {
		for _, p := range l.Addrs {
			if p.Prefix.Addr().Is4() {
				out = append(out, p.Prefix.Addr())
			}
		}
	}
	for _, w := range snap.WireGuardInterfaces {
		if w.Role == "management" && w.Address.IsValid() {
			out = append(out, w.Address.Addr())
		}
	}
	return out
}

// certNames are the names and addresses the self-signed certificate is made for.
func certNames(eng *engine.Engine) ([]string, []net.IP) {
	var names []string
	if h, err := os.Hostname(); err == nil && h != "" {
		names = append(names, h)
	}
	var ips []net.IP
	for _, l := range eng.Snapshot().Host.Links {
		if l.Name == "lo" {
			continue
		}
		for _, p := range l.Addrs {
			if p.Prefix.Addr().Is4() {
				ips = append(ips, net.IP(p.Prefix.Addr().AsSlice()))
			}
		}
	}
	return names, ips
}

// buildPreflight checks what the API container can see of the host: the kernel and its modules.
// (The tools are the executor's: it has them.)
func buildPreflight() *api.PreflightReport {
	env, err := preflight.HostEnv()
	if err != nil {
		return &api.PreflightReport{Status: "warn", Checks: []api.PreflightCheck{{ID: "host", Status: "warn", Message: "the host cannot be inspected from here: " + err.Error()}}}
	}
	now := time.Now().UTC()
	r := &api.PreflightReport{At: &now, Status: "ok"}
	add := func(c api.PreflightCheck) {
		r.Checks = append(r.Checks, c)
		switch {
		case c.Status == "fail":
			r.Status = "fail"
		case c.Status == "warn" && r.Status == "ok":
			r.Status = "warn"
		}
	}
	if err := preflight.CheckKernel(env.Release); err != nil {
		add(api.PreflightCheck{ID: "kernel.version", Status: "fail", Message: err.Error(), Fix: "boot a kernel of " + preflight.MinKernel + " or newer"})
	} else {
		add(api.PreflightCheck{ID: "kernel.version", Status: "ok", Message: "kernel " + strings.TrimSpace(env.Release)})
	}
	for _, m := range preflight.CheckModules(env, preflight.Modules()) {
		c := api.PreflightCheck{ID: "module." + m.Name, Status: "ok", Message: m.Name + " " + m.Status.String() + " (" + m.Feature + ")"}
		if m.Status == preflight.Missing {
			c.Status = "fail"
			if m.Later {
				c.Status = "warn"
			}
			c.Fix = "install the kernel modules for your kernel, e.g. linux-modules-extra"
		}
		add(c)
	}
	return r
}

// apiHealth checks a running server through the loopback (the container health check).
func apiHealth(port int, listen string, stdout, stderr io.Writer) int {
	host := "127.0.0.1"
	if listen != "" {
		if h, p, err := net.SplitHostPort(listen); err == nil {
			host = h
			if n, err := strconv.Atoi(p); err == nil {
				port = n
			}
		}
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the loopback, a self-signed certificate
	res, err := client.Get(fmt.Sprintf("https://%s/api/v1/system/health", net.JoinHostPort(host, fmt.Sprint(port))))
	if err != nil {
		fmt.Fprintf(stderr, "API unhealthy: %v\n", err)
		return 1
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "API unhealthy: status %d\n", res.StatusCode)
		return 1
	}
	fmt.Fprintln(stdout, "API healthy")
	return 0
}

func engineConfig(st *store.Store, ex apply.Exec, o apiOptions, sec *secrets.Store, log *slog.Logger, dhcp engine.DHCP) engine.Config {
	cfg := engine.Config{Store: st, Exec: ex, Namespace: o.namespace, Secrets: sec, Log: log, DHCP: dhcp, ServiceNS: o.serviceNS, DefaultUIPort: o.port,
		GenerationFile: filepath.Join(o.stateDir, "generation")}
	if o.holderPIDFile != "" {
		cfg.ServiceHolderPID = func() int { pid, _ := readHolderPIDFile(o.holderPIDFile); return pid }
		cfg.ServiceHolderNetnsInode = func() uint64 { _, inode := readHolderPIDFile(o.holderPIDFile); return inode }
	}
	return cfg
}

// readHolderPIDFile reads the holder's PID and the inode of the network namespace it was in when it
// wrote the file ("<pid> <inode>", M6b-10); either is 0 when it cannot be read or parsed.
func readHolderPIDFile(path string) (pid int, inode uint64) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, 0
	}
	if n, err := strconv.Atoi(fields[0]); err == nil && n >= 0 {
		pid = n
	}
	if len(fields) > 1 {
		if n, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
			inode = n
		}
	}
	return pid, inode
}

// openAudit opens the audit log with the actions that a caller can make in numbers named: when the log is full they are
// dropped first (P6-AUDIT-15).
func openAudit(dir string, opts ...audit.Option) (*audit.Log, error) {
	return audit.Open(dir, &clock.Real{}, append([]audit.Option{audit.WithBulkActions(api.BulkActions...)}, opts...)...)
}

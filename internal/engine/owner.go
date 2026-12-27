package engine

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/Andste82/chaos-gateway/internal/domain"

	"github.com/Andste82/chaos-gateway/internal/bird"

	"github.com/Andste82/chaos-gateway/internal/wireguard"

	"github.com/Andste82/chaos-gateway/internal/apply"
	"github.com/Andste82/chaos-gateway/internal/clock"
	"github.com/Andste82/chaos-gateway/internal/compiler"
	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/overlay"
	"github.com/Andste82/chaos-gateway/internal/store"
)

// desired is what the apply loop converges to. It is immutable once published.
type desired struct {
	Config     *model.Configuration
	Revision   int64
	Host       compiler.Host
	Generation uint64
	// Identity is which addresses belong to which device (observed state); the compiler fills the
	// device sets from it. A full apply always uses the latest one.
	Identity *domain.Identity
	// IdentityOnly marks a desired state that differs from the one before only in the identity: the
	// apply loop then changes set elements instead of rebuilding the ruleset.
	IdentityOnly bool
	// Changed is the generation of the newest desired state up to this one that changed more than
	// the identity (this one's own generation unless it is IdentityOnly). The apply loop may skip
	// desired states, so IdentityOnly alone does not tell it whether the state carries a change that
	// is no identity change compared with what it applied last: one whose Changed is newer than that
	// does, and is never held back for the window of devices that came or went.
	Changed uint64
	// Overlays are the active overlays of this generation (never part of a revision): the compiler
	// resolves them over the configuration.
	Overlays []model.Overlay
	// RolledBack marks a desired state that restores the committed revision after a commit-confirm
	// rollback (timeout, or an unconfirmed revision found at restart), for AppliedInfo.RolledBack
	// (M5-22).
	RolledBack bool
}

type ownerInit struct {
	revision int64
	config   *model.Configuration
	host     compiler.Host
	// genReserved is the generation high-water mark already persisted to GenerationFile (M5-01);
	// 0 when it is unset or the file does not exist yet.
	genReserved uint64
	// failure is why the active revision, revision, could not be read (a damaged file): config is nil then and the start
	// goes to the last known good revision (recovery.go).
	failure string
}

// command is a request to the state owner.
type command interface{ command() }

// ApplyOptions tune Apply.
type ApplyOptions struct {
	// SkipConfirm commits a lockout-relevant revision without the confirmation window (an
	// explicit request of the caller, e.g. the bootstrap CLI).
	SkipConfirm bool
	// ConfirmTimeout overrides the window; zero means the configuration's setting or the default.
	ConfirmTimeout time.Duration
	// ForceConfirm always waits for confirmation, whatever LockoutRelevant says: the first-start
	// setup (M5-03), which LockoutRelevant never flags since there is no prior configuration to
	// compare against, yet a wrong management interface there locks the admin out just the same.
	ForceConfirm bool
	// Force applies a revision that deletes objects active overlays refer to: those overlays are
	// removed (event overlay_orphaned). Without it such a revision is refused (*ErrOverlaysOrphaned).
	Force bool
	// Actor is who applies the revision, for the events of the overlays it removes or moves.
	Actor model.Actor
}

// Applied is the result of Apply.
type Applied struct {
	Revision   int64
	Generation uint64
	// Status is "active", or "pending_confirm" when the change needs confirmation.
	Status          string
	ConfirmDeadline time.Time
	Duration        time.Duration
	// RemovedOverlays are the ids of the overlays a forced apply removed because the revision
	// deleted what they refer to.
	RemovedOverlays []uuid.UUID
}

type applyReply struct {
	res Applied
	err error
}

type cmdApply struct {
	rev   int64
	opts  ApplyOptions
	reply chan applyReply
}

type cmdConfirm struct {
	rev   int64
	actor model.Actor
	reply chan error
}

type cmdRollback struct {
	rev    int64
	reason string
	reply  chan error
}

type cmdObserve struct {
	host  compiler.Host
	reply chan struct{}
}

type cmdBarrier struct{ reply chan *Snapshot }

// cmdResync makes a new desired state of the current revision: the kernel has drifted in a way no
// event announces (the holder of the service namespace changed).
type cmdResync struct{}

type cmdTimeout struct{ rev int64 }

type cmdWGStatus struct{ status map[string]PeerStatus }
type cmdRoutingStatus struct {
	status map[string]bird.ProtocolStatus
}

type cmdRetry struct{}

// cmdObserved carries a reading of what the gateway sees (leases, neighbors, connections).
type cmdObserved struct {
	obs   observation
	reply chan struct{}
}

type cmdDHCPStatus struct{ err string }

// cmdServiceStatus carries WatchService's last reading of the service namespace.
type cmdServiceStatus struct{ exists, holderMatches, holderExists bool }

// retryDelay is how long the owner waits before it tries a failed apply or rollback again.
const retryDelay = 10 * time.Second

func (cmdApply) command()         {}
func (cmdConfirm) command()       {}
func (cmdRollback) command()      {}
func (cmdObserve) command()       {}
func (cmdResync) command()        {}
func (cmdBarrier) command()       {}
func (cmdTimeout) command()       {}
func (cmdWGStatus) command()      {}
func (cmdRoutingStatus) command() {}
func (cmdRetry) command()         {}
func (cmdObserved) command()      {}
func (cmdDHCPStatus) command()    {}
func (cmdServiceStatus) command() {}

// applyResult is what the apply loop reports about one desired state.
type applyResult struct {
	d      *desired
	target *compiler.Target
	err    error
	took   time.Duration
	// dhcpErr is why the DHCP server did not take the configuration; it does not fail the apply.
	dhcpErr string
	// plan is what a full apply did (or tried): nil for an identity update, which changes only
	// elements of maps. It is set when the apply failed after the plan was built.
	plan *apply.Plan
	// cut is what "also cut existing connections" did after the apply (cut.go); nil when no rule cut.
	cut *cutOutcome
	// cutStuck is why the window of a cut could not be closed, nil while it is closed (cut.go).
	cutStuck error
	// started is the monotonic time at which the apply loop took up this desired state, and execWait how long its plan
	// waited in the executor's queue: the queue wait of the overlay writes it carries (OverlayResult.QueueWait).
	started, execWait time.Duration
}

// inflight is a revision apply the state owner waits for.
type inflight struct {
	cmd     cmdApply
	d       *desired
	started time.Time
	cfg     *model.Configuration
	// failure is set when the apply failed and the previous revision is being restored;
	// restoreGen is the generation of that restore.
	failure    error
	restoreGen uint64
	// removed are the overlays this apply orphaned.
	removed []uuid.UUID
	// moves are the overlays the revision's merge moved, for a commit-confirm rollback to undo.
	moves []overlay.Move
}

type owner struct {
	e   *Engine
	gen uint64
	// changed is the generation of the newest desired state that changed more than the identity
	// (desired.Changed).
	changed uint64
	// fresh are the addresses of the WireGuard peers the last write of a tunnel fault or a blocked endpoint read from the
	// interfaces: what the check of the next write compiles with, next to what the polls saw.
	fresh map[string]netip.AddrPort
	// genPath persists the generation high-water mark (M5-01); empty keeps it per-process.
	// genReserved is the mark already written: ensureGenReserved writes a new one once gen passes it.
	genPath     string
	genReserved uint64
	// counterEpoch is the epoch of the nft counters (trackCounters), 0 before the first apply.
	counterEpoch int64
	// committed is the active revision: what the kernel runs when nothing else is going on.
	committed *desired
	// current is what the apply loop was told to converge to.
	current *desired
	host    compiler.Host
	// pending is the revision that waits for confirmation; the kernel runs it.
	pending *pendingState
	timer   clock.Timer

	// boot is the recovery of the start until a revision has been applied and verified; safe is set while the gateway runs in
	// safe mode (recovery.go)
	boot *bootState
	safe bool

	running *inflight
	queue   []cmdApply
	// barriers wait for the apply of the latest generation.
	barriers []barrier

	// outbox holds replies that are sent after the snapshot is published: a caller that gets its
	// answer must see the state it describes
	outbox      []func()
	retrying    bool
	wgSeen      bool
	routingSeen bool
	// settled is the highest generation the apply loop has reported on, successfully or not
	settled uint64
	snap    Snapshot
	lastApp *compiler.Target
	problem map[string]bool
	// tracker works out identity, device state and their events from observations.
	tracker  *tracker
	identity *domain.Identity
	// observations counts the observations taken in (observed); with the configuration the kernel runs it is what the
	// DNS plan of the snapshot is worked out from, so dnsPlan recomputes it only when one of them changed (dnsOf).
	observations uint64
	dnsOf        *dnsKey
	// ranCfg is the configuration of the last verified apply: the one the kernel runs, a revision that waits for its
	// confirmation included. The DNS plan is worked out from it, as the rest of the DNS proxy's state (the DNS-derived
	// sets, the DNS faults) and the domain Kea hands out (option 15) are, and as the identity is resolved (observed).
	ranCfg *model.Configuration
	// ov is the overlay store and what waits for the kernel to confirm its changes (overlays.go).
	ov *overlayState
	// batch is the run of overlay writes that is being taken in; it is closed (checked and made one
	// generation) before anything else is handled.
	batch *putBatch
}

type pendingState struct {
	d        *desired
	previous int64
	deadline time.Time
	// moves are the overlays the revision's merge moved (inflight.moves): a rollback moves them back.
	moves []overlay.Move
}

type barrier struct {
	gen   uint64
	reply chan *Snapshot
}

func (e *Engine) runOwner(ctx context.Context, init *ownerInit) error {
	o := &owner{e: e, host: init.host, problem: map[string]bool{}, tracker: newTracker()}
	if e.cfg.OfflineAfter > 0 {
		o.tracker.offlineAfter = e.cfg.OfflineAfter
	}
	o.initOverlays()
	o.snap.Host = init.host
	o.genPath = e.cfg.GenerationFile
	o.gen = init.genReserved
	o.genReserved = init.genReserved
	if init.config != nil {
		o.bumpGen()
		o.changed = o.gen
		o.committed = &desired{Config: init.config, Revision: init.revision, Host: init.host, Generation: o.gen, Changed: o.gen}
		o.current = o.committed
		o.snap.Revision, o.snap.Config, o.snap.Generation = init.revision, init.config, o.gen
		e.desired.Store(o.committed)
		e.signal()
		o.prune(init.config)
		o.boot = &bootState{revision: init.revision, cfg: init.config, gen: o.gen}
	} else if init.failure != "" {
		o.recoverUnreadable(init)
	}
	o.publish()
	close(e.ready)
	for {
		if o.batch != nil {
			// overlay writes are being taken in: take what is already waiting, and check them together
			// when nothing is (or the batch is full, or another kind of command comes)
			select {
			case c := <-e.cmds:
				if _, put := c.(cmdOverlayPut); !put || len(o.batch.items) >= maxPutBatch {
					o.finishBatch()
				}
				o.handle(ctx, c)
			default:
				o.finishBatch()
			}
			continue
		}
		select {
		case <-ctx.Done():
			o.shutdown()
			return ctx.Err()
		case c := <-e.cmds:
			o.handle(ctx, c)
		case r := <-e.results:
			o.result(ctx, r)
		}
	}
}

func (o *owner) shutdown() {
	if o.timer != nil {
		o.timer.Stop()
	}
	o.ov.expirer.Stop()
}

// armTimeout makes the owner roll the revision back when the confirmation window runs out. The
// timer's callback hands the command over from a goroutine of its own, so it is never lost when the
// owner is busy.
func (o *owner) armTimeout(rev int64, d time.Duration) {
	e := o.e
	o.timer = e.cfg.Clock.AfterFunc(d, func() {
		go func() {
			select {
			case e.cmds <- cmdTimeout{rev: rev}:
			case <-e.ctx.Done():
			}
		}()
	})
}

// retry applies the desired state again after a failure that nobody is waiting for.
func (o *owner) retry() {
	o.retrying = false
	if o.snap.LastError == "" || o.running != nil || o.current == nil {
		return
	}
	d := o.nextDesired(o.current.Config, o.current.Revision)
	// the second try of the last known good revision at start is still the apply that rolled back
	d.RolledBack = o.boot != nil && o.boot.fallback
	o.converge(d)
}

func (o *owner) scheduleRetry() {
	if o.retrying {
		return
	}
	o.retrying = true
	e := o.e
	delay := retryDelay
	if o.e.cfg.RetryDelay > 0 {
		delay = o.e.cfg.RetryDelay
	}
	if o.boot != nil && o.boot.transportFails > 0 {
		// the executor is not there: asking every few seconds helps nobody (recovery.go)
		delay = bootRetryDelay(delay, o.boot.transportFails)
	}
	o.e.cfg.Clock.AfterFunc(delay, func() {
		go func() {
			select {
			case e.cmds <- cmdRetry{}:
			case <-e.ctx.Done():
			}
		}()
	})
}

// prune removes the secrets that the committed configuration does not use any more (those of
// deleted objects and of older key generations) and old revisions beyond the retention setting
// (§3.6). A revision that waits for confirmation still has its predecessor to go back to, so this
// runs when a revision has become the active one.
//
// The revision prune runs last, after the secrets of every still-existing candidate have been
// protected: Store.Prune also discards a candidate whose base is no longer the active revision,
// whatever the retention count says (it can never be committed any more), and if that ran first a
// candidate's still-unused rotated keys would already be unreachable by the time the WireGuard
// prune looks for candidates to protect. A side effect worth knowing: a sibling candidate based on
// the same, now-superseded revision is reclaimed in this same step, so a concurrent apply of it
// that is still in flight mostly finds it already gone (store.ErrNotFound); one whose check reads the
// store between the commit and this prune gets a revision_conflict with the new active id instead.
func (o *owner) prune(cfg *model.Configuration) {
	if o.e.cfg.Secrets == nil {
		o.pruneRevisions(cfg)
		return
	}
	wgKeep := []*model.Configuration{cfg}
	// a candidate that has not been applied yet may carry rotated keys that exist in the store
	if revs, err := o.e.cfg.Store.List(store.ListOptions{Status: store.StatusCandidate}); err == nil {
		for _, r := range revs {
			if _, c, err := o.e.cfg.Store.Get(r.Id); err == nil {
				wgKeep = append(wgKeep, c)
			}
		}
	}
	if p, ok := o.e.cfg.Store.PendingConfirm(); ok {
		if _, c, err := o.e.cfg.Store.Get(p.Revision); err == nil {
			wgKeep = append(wgKeep, c)
		}
	}
	// the revision the start falls back to (M27) is superseded but not gone: it keeps the keys of what a later revision dropped
	_, fallback, err := o.e.cfg.Store.Fallback()
	if err != nil {
		fallback = nil
	}
	if err := wireguard.PruneKeeping(o.e.cfg.Secrets, fallback, wgKeep...); err != nil {
		o.e.cfg.Log.Warn("cannot remove unused secrets", "error", err)
	}
	o.pruneRevisions(cfg)
}

// pruneRevisions bounds the store to the configured (or default) retention.
func (o *owner) pruneRevisions(cfg *model.Configuration) {
	keep := store.DefaultRetainedRevisions
	if cfg.Settings != nil && cfg.Settings.Retention != nil && cfg.Settings.Retention.Revisions != nil {
		keep = *cfg.Settings.Retention.Revisions
	}
	if removed, err := o.e.cfg.Store.Prune(keep); err != nil {
		o.e.cfg.Log.Warn("cannot prune old revisions", "error", err)
	} else if len(removed) > 0 {
		o.e.cfg.Log.Info("pruned old revisions", "ids", removed)
	}
}

func (o *owner) later(f func()) { o.outbox = append(o.outbox, f) }

func (o *owner) flush() {
	for _, f := range o.outbox {
		f()
	}
	o.outbox = nil
}

func (o *owner) now() time.Time { return o.e.cfg.Clock.Now() }

func (o *owner) publish() {
	o.dnsPlan()
	s := o.snap
	s.Host = o.host
	s.Generation = o.gen
	if o.pending != nil {
		s.Pending = &PendingInfo{Revision: o.pending.d.Revision, Previous: o.pending.previous, Deadline: o.pending.deadline}
	} else {
		s.Pending = nil
	}
	o.e.snap.Store(&s)
}

// dnsKey is what the DNS plan of the snapshot is worked out from: the configuration the kernel runs (the pointer changes
// with every apply of a revision, a rollback and a recovery) and the observation (Identity and Devices change only with
// one).
type dnsKey struct {
	cfg *model.Configuration
	obs uint64
}

// dnsPlan works out the DNS plan of the snapshot (issue #166, plan §2.6) when its inputs may have changed, and keeps
// the one it has otherwise: every snapshot goes out through publish, most of them for something else (an overlay, a
// poll of the peers). The plan is deterministic, so a recompute with the same content gives the same plan, and the DNS
// proxy's configuration moves only when a name or an address does.
func (o *owner) dnsPlan() {
	// The configuration the kernel runs, not the committed one (snap.Config): while a revision waits for its
	// confirmation, the identity is resolved against it (observed), Kea already hands out its domains and the DNS
	// proxy has its sets and faults. Names of the committed revision with the addresses of the pending one would leave
	// a device the pending revision re-adopts under a new UUID without an address (NXDOMAIN), and the short names of a
	// domain the pending revision adds unanswered, for the whole window. Before the first apply the committed revision
	// is what is being applied.
	cfg := o.ranCfg
	if cfg == nil {
		cfg = o.snap.Config
	}
	k := dnsKey{cfg, o.observations}
	if o.dnsOf != nil && *o.dnsOf == k {
		return
	}
	o.dnsOf = &k
	if cfg == nil {
		o.snap.DNS = domain.DNSPlan{}
		return
	}
	// a configured device without a network is named in the domain of the network of its most current address
	o.snap.DNS = domain.DNSNames(cfg, o.snap.Identity, domain.DNSPlacement(cfg, o.snap.Identity))
}

func (o *owner) event(typ string, data map[string]any) { o.e.events.publish(o.now(), typ, data) }

// converge tells the apply loop to bring the kernel to d.
func (o *owner) converge(d *desired) {
	o.current = d
	o.e.desired.Store(d)
	o.e.signal()
}

// nextDesired returns a desired state with a fresh generation for the given configuration.
func (o *owner) nextDesired(cfg *model.Configuration, rev int64) *desired {
	o.bumpGen()
	o.changed = o.gen
	return &desired{Config: cfg, Revision: rev, Host: o.host, Generation: o.gen, Identity: o.identity, Overlays: o.ov.list, Changed: o.gen}
}

// bumpGen advances the generation counter and persists a new reservation block once it runs past
// the last one written (M5-01).
func (o *owner) bumpGen() uint64 {
	o.gen++
	o.ensureGenReserved()
	return o.gen
}

func (o *owner) handle(ctx context.Context, c command) {
	defer func() { o.publish(); o.flush() }()
	switch c := c.(type) {
	case cmdApply:
		if o.running != nil {
			o.queue = append(o.queue, c)
			return
		}
		o.startApply(c)
	case cmdConfirm:
		err := o.confirm(c.rev, c.actor)
		o.later(func() { c.reply <- err })
	case cmdRollback:
		err := o.rollback(c.rev, c.reason)
		o.later(func() { c.reply <- err })
	case cmdTimeout:
		if o.pending != nil && o.pending.d.Revision == c.rev {
			if err := o.rollback(c.rev, "confirmation timeout"); err != nil {
				// the rollback must happen: try again shortly
				o.e.cfg.Log.Error("cannot roll back the unconfirmed revision", "revision", c.rev, "error", err)
				o.armTimeout(c.rev, retryDelay)
			}
		}
	case cmdRetry:
		o.retry()
	case cmdWGStatus:
		o.wireguardStatus(c.status)
	case cmdObserved:
		o.observed(c.obs)
		o.later(func() {
			if c.reply != nil {
				c.reply <- struct{}{}
			}
		})
		o.flush()
	case cmdDHCPStatus:
		o.snap.DHCPError = c.err
		o.publish()
	case cmdServiceStatus:
		o.snap.ServiceHealth = &ServiceHealth{Exists: c.exists, HolderMatches: c.holderMatches, HolderExists: c.holderExists}
		o.publish()
	case cmdRoutingStatus:
		o.routingStatus(c.status)
	case cmdResync:
		if o.current != nil {
			o.converge(o.nextDesired(o.current.Config, o.current.Revision))
		}
	case cmdObserve:
		o.observe(c.host)
		o.later(func() { c.reply <- struct{}{} })
	case cmdBarrier:
		o.barriers = append(o.barriers, barrier{gen: o.gen, reply: c.reply})
		o.releaseBarriers()
	case cmdOverlayPut:
		o.overlayPut(c)
	case cmdOverlayDelete:
		o.overlayDelete(c)
	case cmdOverlayRenew:
		o.overlayRenew(c)
	case cmdOverlayReset:
		o.overlayReset(c)
	case cmdOverlayExpire:
		o.overlayExpire()
	}
}

// observe takes a changed host into the desired state: the next apply compiles the latest
// observed state, so an apply can never restore an outdated address (plan §2.3).
func (o *owner) observe(h compiler.Host) {
	if hostEqual(o.host, h) {
		return
	}
	o.host = h
	// published before it is announced: a waiting preview compiles the snapshot's host
	o.publish()
	o.e.announceHostChange()
	if o.current == nil {
		return // nothing is applied yet: the host is only remembered
	}
	d := o.nextDesired(o.current.Config, o.current.Revision)
	o.converge(d)
	o.event(EventObservedChanged, map[string]any{"generation": d.Generation})
	o.publish()
}

// fail answers an apply that did not start and goes on with the next one in the queue.
func (o *owner) fail(c cmdApply, err error) {
	o.later(func() { c.reply <- applyReply{err: err} })
	o.startQueued()
}

// applicable returns the configuration of a revision that an apply may start from, or the reason it may not: there is
// no such revision, another one waits for confirmation, it is not a candidate, or it was made on a revision that is not
// the active one any more. startApply refuses with exactly these errors.
func (e *Engine) applicable(id int64) (*model.Configuration, error) {
	rev, cfg, err := e.cfg.Store.Get(id)
	if err != nil {
		return nil, err
	}
	if p, ok := e.cfg.Store.PendingConfirm(); ok {
		return nil, &store.ErrConfirmPending{Pending: p.Revision}
	}
	if string(rev.Status) != store.StatusCandidate {
		return nil, &store.ErrNotACandidate{ID: id, Status: string(rev.Status), Want: store.StatusCandidate}
	}
	var base int64 // a candidate of the first revision has no base
	if rev.Base != nil {
		base = *rev.Base
	}
	if active := e.cfg.Store.ActiveID(); base != active {
		return nil, &store.ErrRevisionConflict{Active: active}
	}
	return cfg, nil
}

// CheckApplicable returns why Apply would refuse the revision before it changes anything (it does not exist, another
// revision waits for confirmation, it is not a candidate, or its base is not the active revision), nil when it would
// start. A caller that must do something irreversible before an apply asks first; the answer holds only until the
// next apply or confirmation, so Apply still decides.
func (e *Engine) CheckApplicable(id int64) error {
	_, err := e.applicable(id)
	return err
}

func (o *owner) startApply(c cmdApply) {
	e := o.e
	cfg, err := e.applicable(c.rev)
	if err != nil {
		o.fail(c, err)
		return
	}
	// the overlays: a revision that deletes what an overlay refers to is refused, or removes the
	// overlay (force); a merge moves the overlays of the discovered device. Both are part of the
	// desired state this apply makes, and are taken back with it when it fails.
	changes, moves, err := o.revisionOverlays(cfg, c.opts.Force, o.gen+1)
	if err != nil {
		o.fail(c, err)
		return
	}
	var removed []uuid.UUID
	if len(changes) > 0 {
		for i := range changes {
			changes[i].actor = c.opts.Actor
			if changes[i].Type == overlay.Orphaned {
				removed = append(removed, changes[i].Overlay.Id)
			}
		}
		o.refreshOverlays()
	}
	d := o.nextDesired(cfg, c.rev)
	if len(changes) > 0 {
		o.markOverlays(d.Generation, changes)
	}
	o.running = &inflight{cmd: c, d: d, started: o.now(), cfg: cfg, removed: removed, moves: moves}
	o.converge(d)
	o.publish()
}

// result handles what the apply loop reports.
func (o *owner) result(ctx context.Context, r applyResult) {
	if r.d.Generation > o.settled {
		o.settled = r.d.Generation
	}
	// the snapshot's applied state follows every verified apply, whatever caused it
	if r.err == nil {
		o.snap.Applied = &AppliedInfo{Generation: r.d.Generation, Revision: r.d.Revision, Hash: r.target.Hash, At: o.now(), Uplink: r.target.Uplink,
			Duration: r.took, RolledBack: r.d.RolledBack}
		o.snap.LastError = ""
		o.snap.Problems = r.target.Problems
		o.snap.WireGuardInterfaces = r.target.WireGuard
		o.snap.PeerEndpoints = r.target.Endpoints
		o.snap.WGActions = r.target.WGActions
		o.snap.Bird = r.target.Bird
		o.snap.Bridges = r.target.Bridges
		o.snap.Management = r.target.Management
		o.snap.DeviceNums, o.snap.DeviceNumHigh = r.target.DeviceNums, r.target.DeviceNumHigh
		o.snap.Service = r.target.Service
		o.snap.DNSSets = r.target.DNSSets
		o.snap.DNSFaults = r.target.DNSFaults
		o.snap.TLSCases = r.target.TLSCases
		o.snap.NTPFaults = r.target.NTPFaults
		o.snap.NTPRedirectPorts = r.target.NTPRedirectPorts
		o.snap.NTPPorts = r.target.NTPPorts
		o.snap.ServiceError = ""
		o.snap.CutWindowError = ""
		if r.cutStuck != nil {
			o.snap.CutWindowError = r.cutStuck.Error()
		}
		if h := o.snap.ServiceHealth; r.target.Service != nil && h != nil && !h.HolderExists {
			// M6b-02: input() already compiled this with HolderPID 0 instead of failing the apply;
			// this is only the report of that degradation. A holder that is merely not attached yet
			// (HolderExists true, HolderMatches false) is not degraded: this same apply attaches it.
			o.snap.ServiceError = "the service namespace's holder does not exist: applied without attaching it"
			o.e.cfg.Log.Warn("applied the service namespace without its holder", "exists", h.Exists, "holder_matches", h.HolderMatches)
		}
		o.snap.DHCPError = r.dhcpErr
		o.snap.KeaNetworks = nil
		if r.target.Kea != nil {
			o.snap.KeaNetworks = r.target.Kea.Networks
		}
		o.trackCounters(r.plan, r.d.Generation)
		o.trackFaults(r.target, r.d.Generation, r.plan)
		o.trackRules(r.target, r.d.Generation)
		o.trackForwards(r.target, r.d.Generation)
		o.trackQueues(r.target, r.plan, r.d.Generation, false)
		o.problemEvents(r.target)
		if o.lastApp != nil && o.lastApp.Uplink != r.target.Uplink {
			o.event(EventUplinkChanged, map[string]any{"old": o.lastApp.Uplink, "new": r.target.Uplink})
		}
		o.lastApp = r.target
		o.ranCfg = r.d.Config
		applied := map[string]any{"generation": r.d.Generation, "revision": r.d.Revision, "hash": r.target.Hash}
		if !r.cut.empty() {
			// the rules that cut and the connections they deleted, so a test or the UI can say what the cut did
			applied["cut_rules"], applied["cut_connections"] = r.cut.Rules, r.cut.Connections
			if r.cut.Err != nil {
				applied["cut_error"] = r.cut.Err.Error()
			}
		}
		o.event(EventApplied, applied)
	} else {
		o.snap.LastError = r.err.Error()
		// what a failed apply did to the counters and the leaves is not known: they start new epochs
		o.trackCounters(r.plan, r.d.Generation)
		o.trackQueues(nil, r.plan, r.d.Generation, true)
		o.event(EventApplyFailed, map[string]any{"generation": r.d.Generation, "revision": r.d.Revision, "error": r.err.Error()})
	}

	// the overlay changes this apply carries are confirmed, or taken back when it failed: before the
	// revision flow below builds a restore, which must not contain them
	reverted := o.settleOverlays(r)
	o.bootResult(r)
	if run := o.running; run != nil {
		switch {
		case run.failure == nil && r.d.Generation >= run.d.Generation && r.err == nil:
			o.finishApply(run, r)
		case run.failure == nil && r.d.Generation >= run.d.Generation:
			// the apply failed: restore the committed revision, then tell the caller
			if o.committed == nil {
				o.running = nil
				o.current = nil // nothing committed: later host changes must not apply the failed candidate
				o.e.desired.Store(nil)
				o.later(func() { run.cmd.reply <- applyReply{err: &ErrApplyFailed{Revision: run.cmd.rev, Cause: r.err}} })
				o.startQueued()
				break
			}
			run.failure = r.err
			rd := o.nextDesired(o.committed.Config, o.committed.Revision)
			run.restoreGen = rd.Generation
			o.converge(rd)
		case run.failure != nil && r.d.Generation >= run.restoreGen:
			// the restore has been applied (or failed too): the caller gets the original error
			o.running = nil
			o.later(func() {
				run.cmd.reply <- applyReply{err: &ErrApplyFailed{Revision: run.cmd.rev, Cause: run.failure, Restored: r.err == nil}}
			})
			o.startQueued()
		}
	}
	if reverted && o.current != nil {
		// the kernel is to run the restored overlays: this supersedes every desired state made since
		// the failed one, which may hold the changes that were taken back
		o.converge(o.nextDesired(o.current.Config, o.current.Revision))
	}
	if r.err != nil && o.running == nil && o.pending == nil {
		o.scheduleRetry()
	}
	o.publish()
	o.releaseBarriers()
	o.flush()
}

func (o *owner) problemEvents(t *compiler.Target) {
	now := map[string]bool{}
	for _, p := range t.Problems {
		if p.Code == compiler.CodePortMissing {
			now[p.Network] = true
			if !o.problem[p.Network] {
				o.event(EventNetworkDegraded, map[string]any{"network": p.Network, "reason": p.Message})
			}
		}
	}
	for n := range o.problem {
		if !now[n] {
			o.event(EventNetworkRecovered, map[string]any{"network": n})
		}
	}
	o.problem = now
}

func (o *owner) finishApply(run *inflight, r applyResult) {
	e := o.e
	c := run.cmd
	took := o.now().Sub(run.started)
	needs := !c.opts.SkipConfirm && (c.opts.ForceConfirm || (o.committed != nil && LockoutRelevant(o.committed.Config, run.cfg)))
	if needs {
		timeout := c.opts.ConfirmTimeout
		if timeout <= 0 {
			timeout = confirmTimeout(run.cfg)
		}
		deadline := o.now().Add(timeout)
		prev := e.cfg.Store.ActiveID()
		if _, err := e.cfg.Store.BeginConfirm(run.cmd.rev, o.now(), deadline); err != nil {
			// the kernel runs a revision the store cannot hold in confirmation: restore the committed one
			o.running = nil
			o.converge(o.nextDesired(o.committed.Config, o.committed.Revision))
			o.fail(c, err)
			return
		}
		o.pending = &pendingState{d: run.d, previous: prev, deadline: deadline, moves: run.moves}
		rev := run.cmd.rev
		o.armTimeout(rev, timeout)
		o.event(EventConfirmPending, map[string]any{"revision": rev, "deadline": deadline})
		o.running = nil
		res := Applied{Revision: rev, Generation: r.d.Generation, Status: "pending_confirm", ConfirmDeadline: deadline, Duration: took, RemovedOverlays: run.removed}
		o.later(func() { c.reply <- applyReply{res: res} })
		o.startQueued()
		return
	}
	if _, err := e.cfg.Store.Commit(c.rev, o.now()); err != nil {
		// the kernel runs a revision the store refuses to activate: restore the committed one
		o.running = nil
		if o.committed != nil {
			o.converge(o.nextDesired(o.committed.Config, o.committed.Revision))
		}
		o.fail(c, err)
		return
	}
	o.committed = run.d
	o.leaveSafeMode()    // a revision that is applied and committed ends the recovery of the start and the safe mode
	o.e.TriggerObserve() // the devices of the new revision
	o.prune(run.cfg)
	o.snap.Revision, o.snap.Config = run.d.Revision, run.d.Config
	o.running = nil
	res := Applied{Revision: c.rev, Generation: r.d.Generation, Status: "active", Duration: took, RemovedOverlays: run.removed}
	o.later(func() { c.reply <- applyReply{res: res} })
	o.startQueued()
}

func confirmTimeout(cfg *model.Configuration) time.Duration {
	if cfg.Settings != nil && cfg.Settings.CommitConfirmTimeout != nil {
		if d, err := time.ParseDuration(*cfg.Settings.CommitConfirmTimeout); err == nil && d > 0 {
			return d
		}
	}
	return DefaultConfirmTimeout
}

func (o *owner) startQueued() {
	if len(o.queue) == 0 || o.running != nil {
		return
	}
	next := o.queue[0]
	o.queue = o.queue[1:]
	o.startApply(next)
}

func (o *owner) confirm(rev int64, actor model.Actor) error {
	if o.pending == nil || o.pending.d.Revision != rev {
		return &store.ErrNotACandidate{ID: rev, Status: "not pending", Want: store.StatusPendingConfirm}
	}
	if _, err := o.e.cfg.Store.Confirm(rev, o.now()); err != nil {
		var exp *store.ErrConfirmExpired
		if errors.As(err, &exp) {
			_ = o.rollback(rev, "confirmation expired")
		}
		return err
	}
	if o.timer != nil {
		o.timer.Stop()
	}
	o.committed = o.pending.d
	o.leaveSafeMode()
	o.prune(o.committed.Config)
	o.snap.Revision, o.snap.Config = o.committed.Revision, o.committed.Config
	o.pending = nil
	o.event(EventConfirmed, map[string]any{"revision": rev, "actor": actor, "subject": Subject{Kind: "revision", ID: strconv.FormatInt(rev, 10)}})
	o.publish()
	o.startQueued()
	// identity already used this configuration while it was pending (see observed); confirming it
	// does not change what the kernel runs, but a fresh reading keeps the snapshot's identity in sync
	// without waiting for the next poll.
	o.e.TriggerObserve()
	return nil
}

// rollback ends the waiting for confirmation without confirming: the revision is rolled back and
// the previous one is applied again, and the overlays follow (rollbackOverlays): the moves of the
// revision's merge are undone, and the overlays of objects only the revision had are orphaned.
func (o *owner) rollback(rev int64, reason string) error {
	if o.pending == nil || o.pending.d.Revision != rev {
		return &store.ErrNotACandidate{ID: rev, Status: "not pending", Want: store.StatusPendingConfirm}
	}
	if o.timer != nil {
		o.timer.Stop()
	}
	if _, err := o.e.cfg.Store.Rollback(rev, o.now()); err != nil {
		return err
	}
	p := o.pending
	o.pending = nil
	data := map[string]any{"revision": rev, "reason": reason}
	if o.committed != nil {
		// the revision that is active again, so a client can say "rolled back to revision N"
		data["restored"] = o.committed.Revision
	}
	o.event(EventRolledBack, data)
	if o.committed != nil {
		changes, kept := o.rollbackOverlays(p.d.Config, o.committed.Config, p.moves, o.gen+1)
		if len(changes) > 0 {
			o.refreshOverlays()
		}
		d := o.nextDesired(o.committed.Config, o.committed.Revision)
		d.RolledBack = true
		anyKept := false
		for _, l := range kept {
			anyKept = anyKept || len(l) > 0
		}
		if len(changes) > 0 || anyKept {
			o.markOverlays(d.Generation, changes)
			mark := &o.ov.marks[len(o.ov.marks)-1]
			mark.kept = make(map[*overlay.Checkpoint][]overlayEvent, len(kept))
			for cp, l := range kept {
				evs := make([]overlayEvent, 0, len(l))
				for _, ch := range l {
					evs = append(evs, ch.event(d.Generation))
				}
				mark.kept[cp] = evs
			}
		}
		o.converge(d)
		// the identity was worked out with the rolled-back configuration: the devices it added or
		// merged are discovered again
		o.e.TriggerObserve()
	}
	o.publish()
	o.startQueued()
	return nil
}

func (o *owner) releaseBarriers() {
	if len(o.barriers) == 0 {
		return
	}
	applied := uint64(0)
	if o.snap.Applied != nil {
		applied = o.snap.Applied.Generation
	}
	// a barrier is released when the latest generation was applied or definitively failed
	var keep []barrier
	for _, b := range o.barriers {
		if o.settledAtLeast(b.gen, applied) {
			b.reply <- o.e.snap.Load()
		} else {
			keep = append(keep, b)
		}
	}
	o.barriers = keep
}

func (o *owner) settledAtLeast(gen, applied uint64) bool {
	if o.current == nil {
		return true // nothing to apply
	}
	return o.settled >= gen || applied >= gen
}

func hostEqual(a, b compiler.Host) bool { return reflect.DeepEqual(a, b) }

// observed takes a reading of the gateway's surroundings: the tracker works out which address belongs
// to which device and which devices are online (plan §2.3). A change of identity makes a new desired
// state, flagged so that the apply loop updates set elements instead of rebuilding the ruleset; the
// state it leaves in the snapshot is what the API shows.
func (o *owner) observed(obs observation) {
	cfg := &model.Configuration{}
	switch {
	case o.current != nil:
		// the kernel runs this one, confirmed or not: its devices should get their address at once.
		cfg = o.current.Config
	case o.committed != nil:
		cfg = o.committed.Config
	}
	id, states, events := o.tracker.step(cfg, obs)
	changed := o.identity == nil || !sameIdentity(*o.identity, id, cfg)
	o.identity = &id
	o.snap.Identity, o.snap.Devices, o.snap.Leases, o.snap.Observed = id, states, obs.Leases, o.tracker.observed
	o.observations++ // the DNS plan follows the devices' addresses (dnsPlan)
	if !obs.LeasesUnknown {
		// an observation without the leases leaves out every device known only by its lease: the DNS proxy's
		// configuration keeps holding their names back after a start (api/dns.go)
		o.snap.Observations++
	}
	o.snap.FlowsActive, o.snap.FlowsKnown = o.tracker.flowsActive, o.tracker.flowsKnown
	o.snap.ObserveError = obs.ObserveError

	// the desired state is built before the events are emitted, so device_identity_changed can name
	// the generation it belongs to (spec Event.generation, "set for ... identity changes"); the apply
	// loop may hold a full apply back for the window and coalesce it with newer ones
	// (identityConvergeWindow), the same way a superseded apply never individually reaches the
	// kernel either.
	var d *desired
	if changed && o.current != nil {
		carried := o.changed
		d = o.nextDesired(o.current.Config, o.current.Revision)
		d.IdentityOnly = true
		// only the identity changed: the change before it is still the newest one that is more
		d.Changed, o.changed = carried, carried
	}
	for _, ev := range events {
		if ev.Type == EventDeviceIdentityChanged && d != nil {
			ev.Data["generation"] = d.Generation
		}
		o.event(ev.Type, ev.Data)
	}
	if d != nil {
		// an address change and a device that came or went are element updates of the maps (plan
		// §2.3, "identity changes take a second at most"): they converge at once. When devices that
		// came or went take a full apply after all, the apply loop holds it back for the window.
		o.converge(d)
	}
	o.publish()
}

// identityConvergeWindow bounds how often devices that come or go take a full apply: a host rotating
// MACs, or any other churn that keeps adding devices across several polls, coalesces into at most one
// full apply per window instead of one per poll (M6a-07). It holds back only what is no element
// update (a new device that gets a queue of its own from a rate fault on its network, D18): a device
// that only adds elements of the maps, an address change, and a desired state that also carries
// another change the kernel does not have yet (desired.Changed) converge at once.
const identityConvergeWindow = 2 * time.Second

// sameIdentity compares what the compiler uses: the addresses of every device, and for a device that a
// port forward of cfg sends to, which of them is the most current (the forward's target). The order of
// the others does not matter: a neighbor entry that goes STALE and back on its own reorders them, and
// that alone must not make a new generation (P31-AUDIT-03).
func sameIdentity(a, b domain.Identity, cfg *model.Configuration) bool {
	if !sameAddrMap(a.Addresses, b.Addresses) {
		return false
	}
	for _, f := range domain.Forwards(cfg) {
		if f.Device != "" && !sameAddrs(a.Current[f.Device], b.Current[f.Device]) {
			return false
		}
	}
	return true
}

func sameAddrMap(a, b map[string][]netip.Addr) bool {
	if len(a) != len(b) {
		return false
	}
	for dev, x := range a {
		y, ok := b[dev]
		if !ok || !sameAddrs(x, y) {
			return false
		}
	}
	return true
}

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Andste82/chaos-gateway/internal/audit"
	"github.com/Andste82/chaos-gateway/internal/engine"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// maxStreams bounds the open event streams: each holds a goroutine and a buffer.
const maxStreams = 256

// credentialValid reports whether the session or token of a long-lived request is still good.
func (s *Server) credentialValid(p *Principal) bool {
	switch {
	case p == nil:
		return true
	case p.Kind == "session":
		_, ok := s.cfg.Auth.LookupSession(p.SessionID)
		return ok
	case p.Kind == "token":
		return s.cfg.Auth.TokenValid(p.TokenID)
	}
	return true
}

// keepalive is how often an idle stream gets a comment line (plan §2.15).
var keepalive = 15 * time.Second

// writeTimeout bounds a write to a client: a client that stops reading is disconnected instead of
// holding its goroutine (and, through the full buffer, being dropped by the bus).
var writeTimeout = 10 * time.Second

// publicEvent is the event as the API shows it; internal event types are left out.
type publicEvent struct {
	ID         string              `json:"id"`
	Type       string              `json:"type"`
	Time       time.Time           `json:"time"`
	Data       map[string]any      `json:"data,omitempty"`
	Message    string              `json:"message,omitempty"`
	Generation *int64              `json:"generation,omitempty"`
	Actor      *model.Actor        `json:"actor,omitempty"`
	Subject    *publicEventSubject `json:"subject,omitempty"`
	Run        string              `json:"run,omitempty"`
}

type publicEventSubject struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

var knownTypes = func() map[string]bool {
	m := map[string]bool{}
	for _, t := range []model.EventType{
		model.EventTypeApplied, model.EventTypeApplyFailed, model.EventTypeConfirmPending, model.EventTypeRevisionCreated,
		model.EventTypeRevisionApplied, model.EventTypeRevisionConfirmed, model.EventTypeRevisionRolledBack,
		model.EventTypeNetworkDegraded, model.EventTypeNetworkRestored, model.EventTypeUplinkChanged, model.EventTypeSafeMode,
		model.EventTypeWireguardPeerOnline, model.EventTypeWireguardPeerOffline, model.EventTypeRoutingSessionChanged,
		model.EventTypeRoutingRoutesChanged, model.EventTypeObservedChanged,
		model.EventTypeDeviceDiscovered, model.EventTypeDeviceOnline, model.EventTypeDeviceOffline, model.EventTypeDeviceIdentityChanged, model.EventTypeDhcpLease, model.EventTypeDhcpLeasesDeleted,
		model.EventTypeEventsLost, model.EventTypeOverlayCreated, model.EventTypeOverlayUpdated, model.EventTypeOverlayRemoved,
		model.EventTypeOverlayExpired, model.EventTypeOverlayOrphaned,
		model.EventTypeRunQueued, model.EventTypeRunStarted, model.EventTypeRunStep, model.EventTypeRunCheck, model.EventTypeRunFinished,
		model.EventTypeCaptureStarted, model.EventTypeCaptureStopped, model.EventTypeDiskLow,
		model.EventTypeDnsFaultTriggered, model.EventTypeDnsSetEpoch, model.EventTypeTlsHandshake, model.EventTypeHttpFaultTriggered,
		model.EventTypeNtpAnswered, model.EventTypeNtpQuerySeen, model.EventTypeNtsSeen,
	} {
		m[string(t)] = true
	}
	return m
}()

func (s *Server) toPublic(ev engine.Event) (publicEvent, bool) {
	if !knownTypes[ev.Type] {
		return publicEvent{}, false
	}
	// actor and subject (M5-06) are reported as their own fields, not nested under data too
	data := ev.Data
	for _, k := range []string{"actor", "subject", "run"} {
		if _, ok := data[k]; ok {
			data = maps.Clone(data)
			break
		}
	}
	pe := publicEvent{ID: ev.ID(s.cfg.Engine.BootID()), Type: ev.Type, Time: ev.Time.UTC(), Data: data, Message: describe(ev)}
	if a, ok := data["actor"]; ok {
		if act, ok := a.(model.Actor); ok {
			pe.Actor = &act
		}
		delete(data, "actor")
	}
	if s, ok := data["subject"]; ok {
		if sub, ok := s.(engine.Subject); ok {
			pe.Subject = &publicEventSubject{Kind: sub.Kind, ID: sub.ID, Name: sub.Name}
		}
		delete(data, "subject")
	}
	if r, ok := data["run"].(string); ok {
		pe.Run = r
		delete(data, "run")
	}
	if len(data) == 0 {
		pe.Data = nil
	}
	if g, ok := ev.Data["generation"]; ok {
		switch v := g.(type) {
		case uint64:
			n := int64(v)
			pe.Generation = &n
		case int64:
			pe.Generation = &v
		}
	}
	return pe, true
}

// describe is the activity-log line of an event.
func describe(ev engine.Event) string {
	str := func(k string) string {
		if v, ok := ev.Data[k]; ok {
			return strings.TrimSpace(toString(v))
		}
		return ""
	}
	switch ev.Type {
	case "applied":
		return "configuration applied"
	case "apply_failed":
		return "apply failed: " + str("error")
	case "revision_created":
		return "revision " + str("revision") + " created"
	case "revision_applied":
		return "revision " + str("revision") + " applied"
	case "revision_confirmed":
		return "revision " + str("revision") + " confirmed"
	case "revision_rolled_back":
		if r := str("restored"); r != "" && strings.HasPrefix(str("reason"), "boot") {
			return "revision " + str("revision") + " could not be applied at start: revision " + r + ", the last known good one, is active again"
		}
		return "revision " + str("revision") + " rolled back"
	case "confirm_pending":
		return "revision " + str("revision") + " waits for confirmation"
	case "wireguard_peer_online":
		return "WireGuard peer " + str("peer") + " online"
	case "wireguard_peer_offline":
		return "WireGuard peer " + str("peer") + " offline"
	case "routing_session_changed":
		return "routing session " + str("protocol") + " " + str("state")
	case "device_discovered":
		return "device " + str("name") + " discovered"
	case "device_online":
		return "device " + str("name") + " online"
	case "device_offline":
		return "device " + str("name") + " offline"
	case "device_identity_changed":
		return "device " + str("name") + " has a new address"
	case "dhcp_lease":
		return "DHCP " + str("event") + " " + str("ip") + " for " + str("mac")
	case "dhcp_leases_deleted":
		return "DHCP leases deleted (" + str("count") + ") by the action " + str("overlay")
	case "overlay_created":
		return "overlay " + str("overlay") + " created"
	case "overlay_updated":
		if r := str("reason"); r == "moved" {
			return "overlay " + str("overlay") + " moved to another device"
		}
		return "overlay " + str("overlay") + " replaced"
	case "overlay_removed":
		if r := str("reason"); r != "" && r != "deleted" {
			return "overlay " + str("overlay") + " removed (" + r + ")"
		}
		return "overlay " + str("overlay") + " removed"
	case "overlay_expired":
		return "overlay " + str("overlay") + " expired (" + str("reason") + ")"
	case "overlay_orphaned":
		return "overlay " + str("overlay") + " removed: its target was deleted"
	case "run_queued":
		return "run " + str("name") + " queued behind another run of its target"
	case "run_started":
		return "run " + str("name") + " started"
	case "run_step":
		return "run " + str("name") + ": step " + str("step") + " " + str("status")
	case "run_check":
		return "run " + str("name") + ": check " + str("check_name") + " " + str("status")
	case "run_finished":
		if r := str("reason"); r != "" {
			return "run " + str("name") + " " + str("status") + ": " + r
		}
		return "run " + str("name") + " " + str("status")
	case "capture_started":
		return "capture " + str("capture") + " started"
	case "capture_stopped":
		if m := str("message"); m != "" {
			return "capture " + str("capture") + " stopped (" + str("reason") + "): " + m
		}
		return "capture " + str("capture") + " stopped (" + str("reason") + ")"
	case "disk_low":
		return "the volume of the captures has " + str("free_percent") + " % free space"
	case "dns_fault_triggered":
		return "DNS fault " + str("overlay") + " changed the answer to " + str("name") + " (" + str("rcode") + ")"
	case "tls_handshake":
		who := str("device_name")
		if who == "" {
			who = str("client")
		}
		msg := "TLS handshake of " + who + " to " + str("original_dst") + " (" + str("case") + "): " + str("outcome")
		if a := str("alert"); a != "" {
			msg += ", alert " + a
		}
		if v, ok := ev.Data["violation"].(bool); ok && v {
			msg += ": the device took a certificate it must reject"
		}
		return msg
	case "http_fault_triggered":
		who := str("device_name")
		if who == "" {
			who = str("client")
		}
		acts, _ := ev.Data["actions"].([]string)
		return "HTTP rule (" + strings.Join(acts, ", ") + ") acted on a request of " + who + " to " + str("host") + str("path")
	case "ntp_answered":
		who := str("device_name")
		if who == "" {
			who = str("client")
		}
		return "time fault " + str("overlay") + " shaped the answer of the NTP server to " + who + " (" + str("answer") + ")"
	case "ntp_query_seen":
		who := str("device_name")
		if who == "" {
			who = str("client")
		}
		return who + " asked the NTP server for the time"
	case "nts_seen":
		who := str("device_name")
		if who == "" {
			who = str("client")
		}
		return who + " tried NTS key establishment, which the NTP server cannot answer"
	case "dns_set_epoch":
		return "the DNS-derived set of " + str("pattern") + " was replaced: it starts empty"
	case "safe_mode":
		if active, _ := ev.Data["active"].(bool); !active {
			return "safe mode ended: a revision was applied"
		}
		return "safe mode: " + str("reason")
	case "network_degraded":
		return "network degraded: " + str("reason")
	case "network_restored":
		return "network restored"
	}
	return ""
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	b, _ := json.Marshal(v)
	return strings.Trim(string(b), `"`)
}

// StreamEvents implements GET /events: Server-Sent Events with ids, replay from Last-Event-ID and a
// keepalive comment.
func (s *Server) StreamEvents(c *gin.Context, params model.StreamEventsParams) {
	want := map[string]bool{}
	if params.Types != nil && *params.Types != "" {
		for _, t := range strings.Split(*params.Types, ",") {
			t = strings.TrimSpace(t)
			if !model.EventType(t).Valid() {
				s.write(c, newProblem(model.ErrorCodeBadRequest, "unknown event type %q", t))
				return
			}
			want[t] = true
		}
	}
	var last uint64
	hasLast, lostReason := false, ""
	if params.LastEventID != nil && *params.LastEventID != "" {
		bootID, n, ok := engine.ParseEventID(*params.LastEventID)
		if !ok {
			s.write(c, newProblem(model.ErrorCodeBadRequest, "Last-Event-ID must be an event id"))
			return
		}
		last, hasLast = n, true
		// a client's Last-Event-ID from an earlier boot, or older than what the replay buffer still
		// holds, is told so instead of silently replaying partially or nothing (M5-02).
		switch {
		case bootID != s.cfg.Engine.BootID():
			lostReason = "restart"
		case func() bool { oldest, has := s.cfg.Engine.OldestEventSeq(); return has && last < oldest-1 }():
			lostReason = "expired"
		}
	}
	if n := s.streams.Add(1); n > maxStreams {
		s.streams.Add(-1)
		s.write(c, newProblem(model.ErrorCodeUnavailable, "too many event streams are open"))
		return
	}
	defer s.streams.Add(-1)
	p := principalOf(c)
	rc := http.NewResponseController(c.Writer)
	// an SSE stream is long-lived by design; the server's ReadTimeout (M5-11) must not cut it off.
	_ = rc.SetReadDeadline(time.Time{})
	var replay []engine.Event
	var live <-chan engine.Event
	var cancel func()
	switch {
	case lostReason != "":
		// the client already missed something: replaying from its stale id would repeat the same
		// gap, so it starts fresh from now instead.
		live, cancel = s.cfg.Engine.Subscribe()
	case hasLast:
		replay, live, cancel = s.cfg.Engine.SubscribeFrom(last)
	default:
		live, cancel = s.cfg.Engine.Subscribe()
	}
	defer cancel()

	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Connection", "close") // the stream ends when the server drops a slow client: the connection goes with it
	c.Status(http.StatusOK)
	send := func(raw string) bool {
		if err := rc.SetWriteDeadline(s.clk.Now().Add(writeTimeout)); err != nil {
			s.log.Error("write deadline", "error", err)
		}
		if _, err := c.Writer.WriteString(raw); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send(": stream open\n\n") {
		return
	}
	if lostReason != "" {
		lost := publicEvent{ID: s.cfg.Engine.BootID() + "-0", Type: string(model.EventTypeEventsLost),
			Time: s.clk.Now().UTC(), Data: map[string]any{"reason": lostReason}}
		b, _ := json.Marshal(lost)
		if !send("id: " + lost.ID + "\nevent: " + lost.Type + "\ndata: " + string(b) + "\n\n") {
			return
		}
	}
	emit := func(ev engine.Event) bool {
		pe, ok := s.toPublic(ev)
		if !ok || (len(want) > 0 && !want[pe.Type]) {
			return true
		}
		b, _ := json.Marshal(pe)
		return send("id: " + pe.ID + "\nevent: " + pe.Type + "\ndata: " + string(b) + "\n\n")
	}
	for _, ev := range replay {
		if !emit(ev) {
			return
		}
	}
	tick := s.clk.NewTicker(keepalive)
	defer tick.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case ev, ok := <-live:
			if !ok {
				return // dropped as a slow subscriber: the client reconnects and replays
			}
			if !emit(ev) {
				return
			}
		case <-tick.C():
			// a stream ends with its credential: logout, a revoked or expired token, a password reset
			if !s.credentialValid(p) {
				return
			}
			if !send(": keepalive\n\n") {
				return
			}
		}
	}
}

// auditAction is the spec's pattern of the filter action: an action or a family.
var auditAction = regexp.MustCompile(`^[a-z_]+(\.[a-z_]+)?$`)

// auditFilterOf turns the filters of GET /audit and GET /audit/export into a filter of the log; the server does not
// check query parameters against the spec, so the enums and the pattern are checked here.
func auditFilterOf(since, until *time.Time, actor *string, actorType, via, action, objectKind, objectID *string, revision *int64) (auditFilter, error) {
	var f auditFilter
	if since != nil {
		f.Since = *since
	}
	if until != nil {
		f.Until = *until
	}
	if actor != nil {
		f.Actor = *actor
	}
	if actorType != nil {
		if !model.ListAuditParamsActorType(*actorType).Valid() {
			return f, fmt.Errorf("actor_type must be user, token, run or system, not %q", *actorType)
		}
		f.ActorType = *actorType
	}
	if via != nil {
		if !model.ListAuditParamsVia(*via).Valid() {
			return f, fmt.Errorf("via must be ui, api, cli or system, not %q", *via)
		}
		f.Via = *via
	}
	if action != nil {
		if !auditAction.MatchString(*action) {
			return f, fmt.Errorf("action must be an action (revision.apply) or a family (revision), not %q", *action)
		}
		f.Action = *action
	}
	if objectKind != nil {
		f.ObjectKind = *objectKind
	}
	if objectID != nil {
		f.ObjectID = *objectID
	}
	if revision != nil {
		f.Revision = *revision
	}
	return f, nil
}

// strOf is the string of an enum parameter, nil when it is not given.
func strOf[T ~string](v *T) *string {
	if v == nil {
		return nil
	}
	s := string(*v)
	return &s
}

// auditEntryBody is an entry as GET /audit answers it: the fields the entry has, none that are empty.
func auditEntryBody(e audit.Entry) gin.H {
	b := gin.H{"id": e.ID, "time": e.Time, "actor": e.Actor, "via": e.Via, "action": e.Action}
	if e.Object != nil {
		b["object"] = e.Object
	}
	if e.Revision != 0 {
		b["revision"] = e.Revision
	}
	if e.Detail != "" {
		b["detail"] = e.Detail
	}
	return b
}

// ListAudit implements GET /audit.
func (s *Server) ListAudit(c *gin.Context, params model.ListAuditParams) {
	cursor := ""
	if params.Cursor != nil {
		cursor = *params.Cursor
	}
	limit := 100
	if params.Limit != nil {
		limit = *params.Limit
	}
	f, err := auditFilterOf(params.Since, params.Until, params.Actor, strOf(params.ActorType), strOf(params.Via), params.Action, params.ObjectKind, params.ObjectId, params.Revision)
	if err != nil {
		s.write(c, newProblem(model.ErrorCodeBadRequest, "%v", err))
		return
	}
	items, next, err := s.cfg.Audit.List(f, cursor, limit)
	if err != nil {
		s.write(c, newProblem(model.ErrorCodeBadRequest, "%v", err))
		return
	}
	out := make([]gin.H, 0, len(items))
	for _, e := range items {
		out = append(out, auditEntryBody(e))
	}
	body := gin.H{"items": out}
	if next != "" {
		body["next_cursor"] = next
	}
	c.JSON(200, body)
}

// ExportAudit implements GET /audit/export: the matching entries as JSON Lines, oldest first. The export is recorded
// before it is sent, and after the entries are taken, so the file does not hold its own entry.
func (s *Server) ExportAudit(c *gin.Context, params model.ExportAuditParams) {
	f, err := auditFilterOf(params.Since, params.Until, params.Actor, strOf(params.ActorType), strOf(params.Via), params.Action, params.ObjectKind, params.ObjectId, params.Revision)
	if err != nil {
		s.write(c, newProblem(model.ErrorCodeBadRequest, "%v", err))
		return
	}
	entries := s.cfg.Audit.All(f)
	var b strings.Builder
	for _, e := range entries {
		line, err := json.Marshal(auditEntryBody(e))
		if err != nil {
			s.fail(c, err)
			return
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	detail := fmt.Sprintf("%d entries", len(entries))
	if q := c.Request.URL.Query().Encode(); q != "" {
		detail += " matching " + q
	}
	s.record(c, "audit.export", nil, 0, detail)
	c.Header("Content-Disposition", `attachment; filename="chaosgw-audit-`+s.clk.Now().UTC().Format("20060102T150405Z")+`.jsonl"`)
	c.Data(200, "application/jsonl", []byte(b.String()))
}

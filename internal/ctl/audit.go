package ctl

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// The audit log of the gateway (#180): `chaosctl audit` prints who changed what, newest first, with the filters of
// GET /audit, as the Activity page of the web app does. It needs a token with the scope full, as the API does.

// auditDefaultLimit is how many entries `chaosctl audit` prints without --limit or --all.
const auditDefaultLimit = 50

// auditTime reads --since and --until: an RFC 3339 time, or a span back from now (90m, 24h, 7d).
func auditTime(flag, s string, now time.Time) (string, error) {
	if s == "" {
		return "", nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	var d time.Duration
	if m := tokenTTLDays.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n > maxTokenTTLDays {
			return "", fmt.Errorf("--%s goes back at most %dd", flag, maxTokenTTLDays)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else if v, err := time.ParseDuration(s); err == nil && v > 0 && !strings.Contains(s, "d") {
		d = v
	} else {
		return "", fmt.Errorf("--%s is an RFC 3339 time (2026-12-22T09:00:00Z) or a span back from now (90m, 24h, 7d), not %q", flag, s)
	}
	return now.Add(-d).UTC().Format(time.RFC3339), nil
}

// auditObject prints the object of an entry: its kind and its name or id.
func auditObject(e model.AuditEntry) string {
	if e.Object == nil || e.Object.Kind == nil {
		return "-"
	}
	s := *e.Object.Kind
	switch {
	case e.Object.Name != nil && *e.Object.Name != "":
		s += " " + *e.Object.Name
	case e.Object.Id != nil && *e.Object.Id != "":
		s += " " + *e.Object.Id
	}
	return s
}

// auditActor prints who acted: a token or a run by its name and the first 8 characters of its id, the way the API
// tokens page shows a token.
func auditActor(a model.Actor) string {
	id := a.Id
	if (a.Type == model.ActorTypeToken || a.Type == model.ActorTypeRun) && len(id) > 8 {
		id = id[:8]
	}
	if a.Name != nil && *a.Name != "" && *a.Name != a.Id {
		return fmt.Sprintf("%s %s (%s)", a.Type, *a.Name, id)
	}
	return fmt.Sprintf("%s %s", a.Type, id)
}

func (a *app) auditCmd() *cobra.Command {
	var since, until, actor, actorType, via, action, object string
	var revision int64
	var limit int
	var all bool
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Print the audit log: who changed what, newest first",
		Long: `Prints the audit log of the gateway, newest first: when (UTC), who (the admin user, a token or a run by its name and
the first 8 characters of its id, or the system), through what (ui, api, cli, system), the action, its object
and its detail. The filters combine; --action takes an action (revision.apply) or a family (revision) that
matches all of its actions. --since and --until take an RFC 3339 time or a span back from now (90m, 24h, 7d).
It prints the newest 50 entries unless --limit or --all says otherwise. The gateway keeps an entry for a year
and at most 100,000 entries. It needs the scope full; GET /audit/export downloads the log as JSON Lines.`,
		Example: `  chaosctl audit
  chaosctl audit --since 24h --action revision
  chaosctl audit --actor nightly --via api --all --json
  chaosctl audit --object device:esp32-42`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			q := url.Values{}
			now := a.clk().Now()
			for flag, v := range map[string]string{"since": since, "until": until} {
				t, err := auditTime(flag, v, now)
				if err != nil {
					return &exitError{code: ExitError, err: err}
				}
				if t != "" {
					q.Set(flag, t)
				}
			}
			for k, v := range map[string]string{"actor": actor, "actor_type": actorType, "via": via, "action": action} {
				if v != "" {
					q.Set(k, v)
				}
			}
			if object != "" {
				kind, id, _ := strings.Cut(object, ":")
				if kind == "" {
					return &exitError{code: ExitError, err: fmt.Errorf("--object is a kind (device) or a kind and an id (device:esp32-42), not %q", object)}
				}
				q.Set("object_kind", kind)
				if id != "" {
					q.Set("object_id", id)
				}
			}
			if revision != 0 {
				q.Set("revision", strconv.FormatInt(revision, 10))
			}
			if limit < 1 {
				return &exitError{code: ExitError, err: fmt.Errorf("--limit must be at least 1")}
			}
			if all {
				limit = 0
			}
			cl, err := a.client()
			if err != nil {
				return err
			}
			items := []model.AuditEntry{}
			for {
				page := 500
				if limit > 0 {
					page = min(page, limit-len(items))
				}
				q.Set("limit", strconv.Itoa(page))
				var p model.AuditPage
				if _, err := cl.call(cmd.Context(), http.MethodGet, "/audit", q, nil, &p); err != nil {
					return apiFail(err)
				}
				items = append(items, p.Items...)
				if p.NextCursor == nil || *p.NextCursor == "" || (limit > 0 && len(items) >= limit) {
					break
				}
				q.Set("cursor", *p.NextCursor)
			}
			if a.asJSON {
				a.printJSON(model.AuditPage{Items: items})
				return nil
			}
			if len(items) == 0 {
				fmt.Fprintln(a.env.Stderr, "no entries")
				return nil
			}
			tw := tabwriter.NewWriter(a.env.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "TIME\tACTOR\tVIA\tACTION\tOBJECT\tDETAIL")
			for _, e := range items {
				detail := "-"
				if e.Detail != nil && *e.Detail != "" {
					detail = *e.Detail
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Time.UTC().Format("2006-01-02 15:04:05"), printable(auditActor(e.Actor)), e.Via,
					printable(e.Action), printable(auditObject(e)), printable(detail))
			}
			return tw.Flush()
		},
	}
	f := cmd.Flags()
	f.StringVar(&since, "since", "", "entries at or after this time: RFC 3339 or a span back from now (24h, 7d)")
	f.StringVar(&until, "until", "", "entries before this time: RFC 3339 or a span back from now")
	f.StringVar(&actor, "actor", "", "the actor's id or name (admin, a token's name or id, a run's id, system)")
	f.StringVar(&actorType, "actor-type", "", "user, token, run or system")
	f.StringVar(&via, "via", "", "ui, api, cli or system")
	f.StringVar(&action, "action", "", "an action (revision.apply) or a family (revision)")
	f.StringVar(&object, "object", "", "the object: a kind (device) or a kind and an id (device:esp32-42)")
	f.Int64Var(&revision, "revision", 0, "entries about this revision")
	f.IntVar(&limit, "limit", auditDefaultLimit, "how many entries to print, newest first")
	f.BoolVar(&all, "all", false, "print every matching entry")
	cmd.MarkFlagsMutuallyExclusive("limit", "all")
	return cmd
}

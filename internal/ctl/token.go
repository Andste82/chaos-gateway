package ctl

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// The API tokens of the gateway (#169): `chaosctl token list` prints them without their values and marks the one the
// command runs with, `create` mints one and prints its value once, `revoke` deletes one by id or by name. All three
// need a token with the scope full, as the API does. The web app has the same on its API tokens page.

const (
	// minTokenTTL is the shortest expiry chaosctl asks for: a shorter token is expired before a script can use it.
	minTokenTTL = time.Minute
	// maxTokenTTLDays is the longest expiry, the same 3650 days the web app allows.
	maxTokenTTLDays = 3650
	maxTokenTTL     = maxTokenTTLDays * 24 * time.Hour
)

var tokenTTLDays = regexp.MustCompile(`^(\d+)d$`)

var errTokenTTLForm = errors.New("--expires-in is days alone, like 14d, or a Go duration, like 36h")

// parseTokenTTL reads --expires-in: days alone (14d) or a Go duration (36h, 90m, 1h30m), from one minute to 3650
// days. The days are counted before they are multiplied, so a huge number of days is refused instead of wrapping
// around int64; the result is rounded to whole seconds, so the request never carries µs or ns.
func parseTokenTTL(s string) (time.Duration, error) {
	var d time.Duration
	if m := tokenTTLDays.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n > maxTokenTTLDays {
			return 0, tokenTTLBounds()
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		if strings.Contains(s, "d") {
			return 0, errTokenTTLForm // a mix like 1d12h, which time.ParseDuration does not know either
		}
		v, err := time.ParseDuration(s)
		if err != nil {
			return 0, errTokenTTLForm
		}
		d = v
	}
	d = d.Round(time.Second)
	if d < minTokenTTL || d > maxTokenTTL {
		return 0, tokenTTLBounds()
	}
	return d, nil
}

func tokenTTLBounds() error {
	return fmt.Errorf("--expires-in must be between 1m and %dd", maxTokenTTLDays)
}

// tokenStamp is how the token commands print a time: UTC to the minute, "never" for none.
func tokenStamp(t *time.Time) string {
	if t == nil {
		return "never"
	}
	return t.UTC().Format("2006-01-02 15:04")
}

// sessionTokenID is the id of the token this command runs with, "" when the gateway does not say (an error is no
// reason to fail: it only takes the mark or the warning away).
func (a *app) sessionTokenID(cmd *cobra.Command, cl *client) string {
	var s model.Session
	if _, err := cl.call(cmd.Context(), http.MethodGet, "/auth/session", nil, nil, &s); err != nil {
		return ""
	}
	if s.Token == nil || s.Token.Id == nil {
		return ""
	}
	return s.Token.Id.String()
}

func (a *app) tokenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "API tokens of the gateway (list, create, revoke)",
		Long: `Lists, creates and revokes the API tokens of the gateway, as the API tokens page of the web app does. Every
token command needs a token with the scope full.`,
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "List the API tokens without their values",
		Long: `Lists the API tokens of the gateway, oldest first: name, scope, when it was made, when it was last used ("never"
also after a restart of the gateway, which keeps the last use in memory only), when it expires and its id. The
gateway keeps only a hash of each token, so no value is ever listed. The token this command runs with is marked
with *. Times are UTC; a token is expired from its expiry on (by this machine's clock). It needs the scope full.`,
		Example: `  chaosctl token list
  chaosctl token list --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl, err := a.client()
			if err != nil {
				return err
			}
			items, err := listAll[model.ApiToken](cmd.Context(), cl, "/auth/tokens", nil)
			if err != nil {
				return apiFail(err)
			}
			if a.asJSON {
				if items == nil {
					items = []model.ApiToken{}
				}
				a.printJSON(model.ApiTokenPage{Items: items})
				return nil
			}
			// the list is never empty: the token this command runs with has the scope full and is in it
			self := a.sessionTokenID(cmd, cl)
			now := a.clk().Now()
			marked := false
			tw := tabwriter.NewWriter(a.env.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tSCOPE\tCREATED\tLAST USED\tEXPIRES\tID")
			for _, t := range items {
				name := printable(t.Name)
				if self != "" && t.Id.String() == self {
					name += " *"
					marked = true
				}
				exp := tokenStamp(t.ExpiresAt)
				if t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
					exp = "expired " + exp
				}
				created := t.CreatedAt
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", name, t.Scope, tokenStamp(&created), tokenStamp(t.LastUsedAt), exp, t.Id)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			if marked {
				fmt.Fprintln(a.env.Stderr, "* the token this command uses")
			}
			return nil
		},
	}

	var scope, expiresIn, out string
	create := &cobra.Command{
		Use:   "create <name> --scope read|overlays|full [--expires-in 90d] [--out FILE]",
		Short: "Create an API token and print its value once",
		Long: `Creates an API token and prints its value once: the gateway keeps only its hash and cannot show it again. The value
goes alone to standard output (so 'chaosctl token create ci --scope overlays > ci.token' catches it), what the
gateway made of it goes to standard error. With --out the value is written to that file with mode 0600 instead;
the file is made before the token, so a path that cannot be written creates none, and a token whose file cannot be
finished afterwards is revoked again, as nobody has its value.
Put the value into your CI system's secret store or a file; do not let a CI log print it.

--scope is required: read (dashboards and monitoring: every read, the event stream and explain, including the
download of captures not marked sensitive), overlays (CI jobs and tests: faults, profiles, runs, captures and
diagnostics; not the configuration; it can impair any target, so treat it as a lab-wide credential) or full
(everything the admin can do). Without --expires-in the token never expires; --expires-in takes days alone (90d) or a Go duration (36h, 90m), from 1m to 3650d.

Names may repeat; 'chaosctl token revoke' then needs the id. With --json the answer of the gateway is printed,
the value included (without it when --out writes the value to a file). It needs the scope full.`,
		Example: `  chaosctl token create ci-nightly --scope overlays --expires-in 90d --out ci-nightly.token
  chaosctl token create grafana --scope read`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch model.TokenScope(scope) {
			case "":
				return failf(ExitError, "--scope is required: read, overlays or full")
			case model.Read, model.Overlays, model.Full:
			default:
				return failf(ExitError, "--scope %s: one of read, overlays or full", printable(scope))
			}
			body := model.ApiTokenCreate{Name: args[0], Scope: model.TokenScope(scope)}
			if cmd.Flags().Changed("expires-in") {
				d, err := parseTokenTTL(expiresIn)
				if err != nil {
					return failf(ExitError, "%v", err)
				}
				s := d.String()
				body.ExpiresIn = &s
			}
			cl, err := a.client()
			if err != nil {
				return err
			}
			// The file is made before the gateway makes the token: the gateway shows the value once, so a path that
			// cannot be written (a missing or read-only directory) must be refused while nothing exists yet.
			var file *atomicFile
			if out != "" {
				if file, err = openAtomic(out, privateFileMode); err != nil {
					return failf(ExitError, "--out: %v; no token was created", err)
				}
				defer file.abort()
			}
			var made model.ApiTokenCreated
			if _, err := cl.call(cmd.Context(), http.MethodPost, "/auth/tokens", nil, body, &made); err != nil {
				return apiFail(err)
			}
			expires := "never expires"
			if made.ExpiresAt != nil {
				expires = "expires " + tokenStamp(made.ExpiresAt) + " UTC"
			}
			fmt.Fprintf(a.env.Stderr, "created token %s (scope %s, %s, id %s); the value is shown only now\n", printable(made.Name), made.Scope, expires, made.Id)
			if file != nil {
				if err := file.commit(func(w io.Writer) error { _, err := io.WriteString(w, made.Token+"\n"); return err }); err != nil {
					// The write failed after the token was made (a full disk, the directory changed): its value is
					// lost, and a token nobody holds is revoked rather than left valid, perhaps for ever. The value
					// is not printed instead: in a CI job standard output is the log it must not reach.
					if _, rerr := cl.call(cmd.Context(), http.MethodDelete, "/auth/tokens/"+url.PathEscape(made.Id.String()), nil, nil, nil); rerr != nil {
						return failf(ExitError, "--out: %v; the value of token %s is lost and revoking it failed (%v): revoke it with 'chaosctl token revoke %s'", err, printable(made.Name), rerr, made.Id)
					}
					return failf(ExitError, "--out: %v; the value of token %s is lost, so the token was revoked", err, printable(made.Name))
				}
				fmt.Fprintf(a.env.Stderr, "wrote %s\n", out)
				if a.asJSON {
					a.printJSON(model.ApiToken{CreatedAt: made.CreatedAt, ExpiresAt: made.ExpiresAt, Id: made.Id, LastUsedAt: made.LastUsedAt, Name: made.Name, Scope: made.Scope})
				}
				return nil
			}
			if a.asJSON {
				a.printJSON(made)
				return nil
			}
			fmt.Fprintln(a.env.Stdout, made.Token)
			return nil
		},
	}
	create.Flags().StringVar(&scope, "scope", "", "read, overlays or full (required)")
	create.Flags().StringVar(&expiresIn, "expires-in", "", "expire after this long: days (90d) or a Go duration (36h); default: never")
	create.Flags().StringVarP(&out, "out", "o", "", "write the value to this file (mode 0600) instead of standard output")

	revoke := &cobra.Command{
		Use:   "revoke <id|name>",
		Short: "Revoke an API token by its id or its name",
		Long: `Revokes an API token: every new request with it gets 401 at once, and an event stream it has open ends within 15
seconds. What the token started keeps going: its overlays stay until they expire or are removed, its runs and
captures until they end, and the token can no longer reset them itself. Remove them with "chaosctl overlay delete"
(see "chaosctl overlay list") and "chaosctl abort", or with "chaosctl reset --all", which removes every owner's
overlays and runs. This cannot be undone. The argument is the token's id or, when no token has that id, its exact
name; a name that several tokens have is refused with their ids. Revoking the token this command runs with works and
is said on standard error: the next command with it gets 401. It needs the scope full.`,
		Example: `  chaosctl token revoke ci-nightly
  chaosctl token revoke 3f0c9b6e-1d2a-4c55-9a51-6f1b2a7c8d90`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl, err := a.client()
			if err != nil {
				return err
			}
			items, err := listAll[model.ApiToken](cmd.Context(), cl, "/auth/tokens", nil)
			if err != nil {
				return apiFail(err)
			}
			// the id first, so that a token whose name looks like another token's id is still found by its id;
			// then the exact name (names are free text, so the match is case-sensitive)
			var found []model.ApiToken
			for _, t := range items {
				if t.Id.String() == args[0] {
					found = []model.ApiToken{t}
					break
				}
			}
			if len(found) == 0 {
				for _, t := range items {
					if t.Name == args[0] {
						found = append(found, t)
					}
				}
			}
			switch len(found) {
			case 0:
				return failf(ExitError, "no token %s", printable(args[0]))
			case 1:
			default:
				ids := make([]string, len(found))
				for i, t := range found {
					ids[i] = t.Id.String()
				}
				return failf(ExitError, "%d tokens are named %s; revoke one by its id: %s", len(found), printable(args[0]), strings.Join(ids, ", "))
			}
			t := found[0]
			// asked before the DELETE: once this command has revoked its own token, the question gets 401
			self := a.sessionTokenID(cmd, cl)
			if _, err := cl.call(cmd.Context(), http.MethodDelete, "/auth/tokens/"+url.PathEscape(t.Id.String()), nil, nil, nil); err != nil {
				return apiFail(err)
			}
			if a.asJSON {
				a.printJSON(t)
			} else {
				fmt.Fprintf(a.env.Stdout, "revoked token %s (%s)\n", printable(t.Name), t.Id)
			}
			if self == t.Id.String() {
				fmt.Fprintln(a.env.Stderr, "this was the token chaosctl used: its next request gets 401")
			}
			return nil
		},
	}

	cmd.AddCommand(list, create, revoke)
	return cmd
}

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/secrets"
	"github.com/Andste82/chaos-gateway/internal/store"
	"github.com/Andste82/chaos-gateway/internal/wireguard"
)

// runSchemaRestore is `chaosgw schema-restore`: the way back from an update that migrated the configuration to a schema
// version the release before cannot read (plan D41, #179). It puts back the backups the migration wrote (<file>.bak-vN), so
// that the revisions are as they were when this version first started; revisions made since are moved into a directory of
// their own and kept, and their ids are not used again. It runs with the API stopped, in a throw-away container of the NEW
// image (the old one does not have it), and the release that reads the restored version is installed afterwards with
// update.sh (docs/recovery.md, "Going back to an older release").
//
// It puts back revisions, not keys: this version deleted the WireGuard keys of what was removed or rotated after the update
// (wireguard.PruneKeeping), so it checks, read-only, that the restored active and last known good revisions still have
// theirs in --secrets-dir, and says which are gone (also with --dry-run, before anything changes).
func runSchemaRestore(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("chaosgw schema-restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "/var/lib/chaosgw/state", "directory of the revisions")
	to := fs.Int("to", 0, "the schema version to go back to (default: the version of the last update, the newest the configuration has a backup of)")
	dryRun := fs.Bool("dry-run", false, "say what would be restored and moved, and change nothing")
	secretsDir := fs.String("secrets-dir", "/var/lib/chaosgw/secrets", "directory of the WireGuard keys, read only to check that the restored revisions still have theirs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *to < 0 || *to >= store.SchemaVersion {
		fmt.Fprintf(stderr, "usage: chaosgw schema-restore [--state-dir <dir>] [--secrets-dir <dir>] [--to <version below %d>] [--dry-run]\n", store.SchemaVersion)
		return 2
	}
	rep, err := store.RestoreBackup(*stateDir, store.RestoreOptions{To: *to, Now: time.Now(), DryRun: *dryRun})
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintf(stderr, "chaosgw schema-restore: the configuration in %s is in use: the gateway is running; stop its API first (docker compose stop api) and run this again\n", *stateDir)
			return 1
		}
		fmt.Fprintf(stderr, "chaosgw schema-restore: %v\n", err)
		return 1
	}
	if rep.Unchanged {
		fmt.Fprintf(stdout, "the configuration in %s is at schema version %d already: nothing to restore\n", *stateDir, rep.To)
		return 0
	}
	verb, moveVerb := "restored", "are kept in"
	if *dryRun {
		verb, moveVerb = "would restore", "would be moved to"
	}
	fmt.Fprintf(stdout, "%s %d files of schema version %d in %s: the configuration as it was when this gateway was updated from a release that reads that version\n",
		verb, len(rep.Restored), rep.To, *stateDir)
	if len(rep.MovedRevisions) > 0 {
		ids := make([]string, len(rep.MovedRevisions))
		for i, id := range rep.MovedRevisions {
			ids[i] = fmt.Sprint(id)
		}
		fmt.Fprintf(stdout, "the revisions made since (%s) %s %s; the older release does not have them, and their ids are not used again\n", strings.Join(ids, ", "), moveVerb, rep.MovedTo)
	} else if len(rep.Moved) > 0 {
		fmt.Fprintf(stdout, "%d files made since %s %s\n", len(rep.Moved), moveVerb, rep.MovedTo)
	}
	fmt.Fprintf(stdout, "the active revision is %d; new revisions start at %d\n", rep.Active, rep.NextID)
	checkRestoredKeys(stdout, rep, *secretsDir)
	if *dryRun {
		fmt.Fprintln(stdout, "dry run: nothing was changed")
		return 0
	}
	fmt.Fprintf(stdout, "now install the release that reads schema version %d, without starting this version again: cd /opt/chaosgw && sudo ./update.sh --version <that version> --no-wait (docs/recovery.md)\n", rep.To)
	return 0
}

// checkRestoredKeys says whether the restored active and last known good revisions still have their WireGuard keys. The
// older release applies the active revision at its start and falls back to the last known good one; a revision whose key is
// gone does not apply (the executor has no key for the interface or no preshared key for a peer), and with both the gateway
// ends in safe mode. It changes nothing: what to do is the administrator's choice (docs/recovery.md).
func checkRestoredKeys(stdout io.Writer, rep store.RestoreReport, secretsDir string) {
	sec, err := secrets.OpenReadOnly(secretsDir)
	if err != nil {
		fmt.Fprintf(stdout, "the WireGuard keys of the restored revisions were not checked: %v (mount the secrets directory read-only: -v %s:%s:ro)\n", err, secretsDir, secretsDir)
		return
	}
	type rev struct {
		id   int64
		role string
	}
	revs := []rev{{rep.Active, "the active revision"}}
	if rep.LastKnownGood != 0 && rep.LastKnownGood != rep.Active {
		revs = append(revs, rev{rep.LastKnownGood, "the last known good revision"})
	}
	gone, unchecked := false, false
	for _, r := range revs {
		if r.id == 0 {
			continue
		}
		raw, ok := rep.Configurations[r.id]
		var cfg model.Configuration
		if !ok || json.Unmarshal(raw, &cfg) != nil {
			fmt.Fprintf(stdout, "the WireGuard keys of %s (%d) were not checked: its file does not read\n", r.role, r.id)
			unchecked = true
			continue
		}
		missing, err := wireguard.MissingKeys(&cfg, sec)
		if err != nil {
			fmt.Fprintf(stdout, "the WireGuard keys of %s (%d) were not checked: %v\n", r.role, r.id, err)
			unchecked = true
			continue
		}
		if len(missing) > 0 {
			gone = true
			fmt.Fprintf(stdout, "warning: %s (%d) names WireGuard keys this gateway no longer has: %s\n", r.role, r.id, strings.Join(missing, "; "))
		}
	}
	if gone {
		fmt.Fprintln(stdout, "warning: they were deleted after the update, when a WireGuard network was removed or a key rotated and that was committed. The older release does not apply a revision without its keys and ends in safe mode when neither applies: put the secrets directory back from a backup made before the update, or make a new revision in the older release, which makes new keys for those that are gone (their peers need their new configuration) (docs/recovery.md)")
		return
	}
	if unchecked {
		// never the all-clear for a revision whose keys were not looked at: the older release may still lack them
		fmt.Fprintln(stdout, "warning: the WireGuard keys of a restored revision were not checked (above): the older release does not apply a revision without its keys. Check that the secrets directory is complete before you go back (docs/recovery.md)")
		return
	}
	fmt.Fprintln(stdout, "the WireGuard keys of the restored revisions are on this gateway")
}

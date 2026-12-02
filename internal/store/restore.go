package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file is the way back from a migration (plan D41, #179): `chaosgw schema-restore` puts the backups that migrateAll
// wrote (<file>.bak-v<N>) back, so that the release that reads schema version N opens the store again. The backups are the
// store as it was at the upgrade; what was made since is moved aside, not deleted. It runs with the API stopped.

// restoreMarker exists from the first change of a restore to its last. This build refuses to open a store that has it
// (ErrRestoreInterrupted): it would migrate a half-restored store again. An older build never sees it, because the restore
// removes it when it is done, and it lies outside the files an older build reads.
const restoreMarker = "schema-restore.inprogress"

// RestoreOptions say what RestoreBackup does.
type RestoreOptions struct {
	// To is the schema version to go back to; 0 is the newest version the pointer has a backup of, which is the one of the
	// last upgrade.
	To int
	// Now names the directory the newer files are moved to.
	Now time.Time
	// DryRun plans the restore and changes nothing.
	DryRun bool
}

// RestoreReport says what RestoreBackup did, or with DryRun would do.
type RestoreReport struct {
	// To is the schema version the store is at afterwards.
	To int
	// Restored are the files put back from their backups, relative to the directory. The pointer is not among them; it is
	// put back last, and Active and NextID say what it holds.
	Restored []string
	// Moved are the files that were written after the upgrade (of a version above To, without a backup), relative to the
	// directory; they are in MovedTo now.
	Moved []string
	// MovedRevisions are the ids of the revisions among Moved: revisions made after the upgrade, which the older build does
	// not have. Their ids are not used again.
	MovedRevisions []int64
	// MovedTo is the directory the moved files are kept in, empty when nothing was moved.
	MovedTo string
	// Active is the active revision of the restored pointer.
	Active int64
	// NextID is the id the next revision gets.
	NextID int64
	// LastKnownGood is the last known good revision of the restored pointer, the one the older build falls back to when the
	// active one cannot be applied; 0 when it has none.
	LastKnownGood int64
	// Configurations are the configurations (the `configuration` member of the revision file, as the older build reads it)
	// of Active and LastKnownGood. The restore puts back revisions, not the secrets: the caller checks that the keys they
	// name are still there (`chaosgw schema-restore`, wireguard.MissingKeys), because the newer build pruned the keys of
	// what was deleted or rotated after the upgrade. A revision whose file does not parse is left out; the older build
	// reports it.
	Configurations map[int64]json.RawMessage
	// Unchanged is true when the store was at version To already: there was nothing to restore.
	Unchanged bool
}

// ErrNothingToRestore means the pointer is of a newer schema version and has no backup of an older one: the store was never
// migrated by this build (or the backups were deleted), so there is no state of an older version to go back to.
type ErrNothingToRestore struct{ Dir string }

func (e *ErrNothingToRestore) Error() string {
	return fmt.Sprintf("store: %s has no backup of an older schema version (config.json.bak-vN): it was never migrated, so there is nothing to restore; use a backup of the data directory", e.Dir)
}

type restoreMarkerFile struct {
	To    int    `json:"to"`
	Stamp string `json:"stamp"`
}

func checkRestoreMarker(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, restoreMarker)); err == nil {
		return &ErrRestoreInterrupted{Dir: dir}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// restorePlan is what RestoreBackup does, computed from what is on disk, so that a rerun after a crash computes the rest.
type restorePlan struct {
	restore []string // relative paths put back from their backup of version `to`
	move    []string // relative paths of a newer version without a backup
	pointer []byte   // the new config.json, nil when it stays as it is
	nextID  int64
	active  int64
	lkg     int64 // the last known good revision of the restored pointer
}

// RestoreBackup puts back the backups of schema version o.To (or of the last upgrade) in the store in dir, so that the
// release that reads that version opens it again (plan D41). For every file of the pointer and of the revisions:
//   - a file at that version or older is kept;
//   - a newer one with a backup <file>.bak-v<To> is put back as it was at the upgrade, and so is a file that is gone since
//     (a revision pruned after the upgrade comes back), unless the pointer is at that version already: then the restore is
//     done, and a file that is gone was deleted by the older build since;
//   - a newer one without a backup was made after the upgrade: it is moved to <dir>/schema-restore-<stamp>/, with its
//     path, and kept.
//
// The pointer is put back last, with its next_id raised above every id that was ever handed out, so that the store's rule
// that ids are never reused holds across the round trip. The backups stay. The store must not be open (ErrLocked otherwise).
// A crash in between leaves a marker that this build refuses to open (ErrRestoreInterrupted), and running RestoreBackup again
// finishes the restore.
func RestoreBackup(dir string, o RestoreOptions) (RestoreReport, error) {
	if o.To < 0 || o.To >= SchemaVersion {
		return RestoreReport{}, fmt.Errorf("store: cannot restore schema version %d: this build writes version %d, a restore goes back to an older one (1 to %d)", o.To, SchemaVersion, SchemaVersion-1)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		return RestoreReport{}, fmt.Errorf("store: %s holds no configuration: %w", dir, err)
	}
	lock, err := lockDir(dir)
	if err != nil {
		return RestoreReport{}, err
	}
	defer unlockDir(lock)

	marker, err := readRestoreMarker(dir)
	if err != nil {
		return RestoreReport{}, err
	}
	to := o.To
	if marker != nil {
		if to != 0 && to != marker.To {
			return RestoreReport{}, fmt.Errorf("store: an interrupted restore to schema version %d is not finished; finish it first", marker.To)
		}
		to = marker.To
	}
	pointerVersion := 0
	if raw, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		if v, err := schemaVersionOf(raw); err == nil {
			pointerVersion = v
		}
	}
	if to == 0 {
		to = newestPointerBackup(dir)
		if pointerVersion >= 1 && pointerVersion < SchemaVersion {
			// the pointer is at an older version already: a restore that got that far, a migration that did not, or a
			// store that was never migrated; the restore goes to that version and finishes what is left, if anything
			to = pointerVersion
		}
		if to == 0 {
			return RestoreReport{}, &ErrNothingToRestore{Dir: dir}
		}
	}
	// A pointer at that version without the marker is a store the older build reads: a restore that finished (perhaps long
	// ago, and the older build has run since), a migration interrupted before its pointer, or a store that was never
	// migrated. A newer file is still put back (the migration writes the pointer last), but a file that is gone stays gone:
	// the backups stay after a restore, and the older build prunes revisions without knowing them, so a backup whose file is
	// gone is of a revision the older build deleted since, not one the newer build pruned
	settled := marker == nil && pointerVersion >= 1 && pointerVersion <= to
	if !o.DryRun {
		for _, d := range []string{dir, filepath.Join(dir, "revisions")} {
			if err := removeTempFiles(d); err != nil {
				return RestoreReport{}, err
			}
		}
	}
	stamp := o.Now.UTC().Format("20060102T150405Z")
	if marker != nil {
		stamp = marker.Stamp
	}
	movedTo := filepath.Join(dir, "schema-restore-"+stamp)
	plan, err := planRestore(dir, to, movedTo, !settled)
	if err != nil {
		return RestoreReport{}, err
	}
	rep := RestoreReport{To: to, Restored: plan.restore, Moved: plan.move, Active: plan.active, NextID: plan.nextID, LastKnownGood: plan.lkg}
	rep.Configurations = restoredConfigurations(dir, to, plan)
	for _, rel := range plan.move {
		if id, ok := revisionIDOf(rel); ok && !strings.HasSuffix(rel, ".status.json") {
			rep.MovedRevisions = append(rep.MovedRevisions, id)
		}
	}
	if len(plan.move) > 0 || dirExists(movedTo) {
		rep.MovedTo = movedTo
	}
	if marker == nil && len(plan.move) == 0 && len(plan.restore) == 0 && plan.pointer == nil {
		rep.Unchanged = true
		return rep, nil
	}
	if o.DryRun {
		return rep, nil
	}

	if marker == nil {
		raw, _ := json.Marshal(restoreMarkerFile{To: to, Stamp: stamp})
		if err := writeFileAtomic(filepath.Join(dir, restoreMarker), append(raw, '\n'), 0o640); err != nil {
			return RestoreReport{}, err
		}
	}
	for _, rel := range plan.move {
		dst := filepath.Join(movedTo, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return RestoreReport{}, err
		}
		if err := os.Rename(filepath.Join(dir, rel), dst); err != nil {
			return RestoreReport{}, err
		}
	}
	if len(plan.move) > 0 {
		for _, d := range []string{filepath.Join(movedTo, "revisions"), filepath.Join(dir, "revisions")} {
			if err := syncDir(d); err != nil {
				return RestoreReport{}, err
			}
		}
	}
	for _, rel := range plan.restore {
		raw, err := os.ReadFile(backupPath(filepath.Join(dir, rel), to))
		if err != nil {
			return RestoreReport{}, err
		}
		if err := writeFileAtomic(filepath.Join(dir, rel), raw, 0o640); err != nil {
			return RestoreReport{}, err
		}
	}
	// the pointer last: until it is back, an older build's schema check still refuses the store
	if plan.pointer != nil {
		if err := writeFileAtomic(filepath.Join(dir, "config.json"), plan.pointer, 0o640); err != nil {
			return RestoreReport{}, err
		}
	}
	if err := os.Remove(filepath.Join(dir, restoreMarker)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return RestoreReport{}, err
	}
	return rep, syncDir(dir)
}

func readRestoreMarker(dir string) (*restoreMarkerFile, error) {
	raw, err := os.ReadFile(filepath.Join(dir, restoreMarker))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m restoreMarkerFile
	if err := json.Unmarshal(raw, &m); err != nil || m.To < 1 || m.To >= SchemaVersion || m.Stamp == "" || strings.ContainsAny(m.Stamp, "/.") {
		return nil, &ErrCorrupt{filepath.Join(dir, restoreMarker), "it does not say which restore was interrupted"}
	}
	return &m, nil
}

// newestPointerBackup is the highest N < SchemaVersion of a config.json.bak-vN, 0 when there is none.
func newestPointerBackup(dir string) int {
	for v := SchemaVersion - 1; v >= 1; v-- {
		if _, err := os.Stat(backupPath(filepath.Join(dir, "config.json"), v)); err == nil {
			return v
		}
	}
	return 0
}

// planRestore plans a restore to version `to`; bringBack says whether a file that is gone comes back from its backup (it was
// pruned by the newer build after the upgrade), or stays gone (the older build pruned it after an earlier restore).
func planRestore(dir string, to int, movedTo string, bringBack bool) (restorePlan, error) {
	var p restorePlan
	suffix := fmt.Sprintf(".bak-v%d", to)
	paths := map[string]bool{}
	var highest int64
	entries, err := os.ReadDir(filepath.Join(dir, "revisions"))
	if err != nil {
		return p, err
	}
	for _, e := range entries {
		name := e.Name()
		if b, ok := strings.CutSuffix(name, suffix); ok {
			name = b
		}
		id, ok := revisionIDOf("revisions/" + name)
		if !ok {
			continue // .lock, backups of other versions
		}
		paths["revisions/"+name] = true
		highest = max(highest, id)
	}
	// revisions moved by an interrupted run of this restore still count for the ids
	if moved, err := os.ReadDir(filepath.Join(movedTo, "revisions")); err == nil {
		for _, e := range moved {
			if id, ok := revisionIDOf("revisions/" + e.Name()); ok {
				highest = max(highest, id)
			}
		}
	}
	rels := make([]string, 0, len(paths))
	for rel := range paths {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		switch restoreAction(filepath.Join(dir, rel), to) {
		case actionRestore:
			if _, err := os.Stat(filepath.Join(dir, rel)); errors.Is(err, os.ErrNotExist) && !bringBack {
				continue
			}
			p.restore = append(p.restore, rel)
		case actionMove:
			// Made after the upgrade: the migration backed up every file there was. A status file without a backup whose
			// revision file is kept belongs to a revision that had no status at the upgrade either (it was corrupt then),
			// and after the move it is as the older build saw it.
			p.move = append(p.move, rel)
		}
	}

	// The pointer: as it is when it is at version `to` already (a store whose migration was interrupted before the
	// pointer, or a restore that got that far), else its backup; in both cases with next_id above every id there was.
	state := filepath.Join(dir, "config.json")
	current, err := os.ReadFile(state)
	if err != nil {
		return p, err
	}
	source := current
	switch restoreAction(state, to) {
	case actionRestore:
		if source, err = os.ReadFile(backupPath(state, to)); err != nil {
			return p, err
		}
	case actionMove:
		return p, &ErrNothingToRestore{Dir: dir}
	}
	var old struct {
		Active        int64  `json:"active"`
		LastKnownGood int64  `json:"last_known_good"`
		NextID        *int64 `json:"next_id"`
	}
	if err := json.Unmarshal(source, &old); err != nil || old.NextID == nil {
		return p, &ErrCorrupt{state, "the pointer to restore has no next_id"}
	}
	var cur struct {
		NextID int64 `json:"next_id"`
	}
	_ = json.Unmarshal(current, &cur)
	p.nextID = max(*old.NextID, cur.NextID, highest+1)
	p.active, p.lkg = old.Active, old.LastKnownGood
	pointer, err := setTopLevelInt(source, "next_id", *old.NextID, p.nextID)
	if err != nil {
		return p, &ErrCorrupt{state, err.Error()}
	}
	if string(pointer) != string(current) {
		p.pointer = pointer
	}
	return p, nil
}

// restoredConfigurations reads the configurations of the restored pointer's active and last known good revisions from where
// the older build will read them: the backup for a file the plan puts back, the file itself for one it keeps. It reads the
// same before and after the restore (the backups stay), so a dry run reports what the restore will leave.
func restoredConfigurations(dir string, to int, p restorePlan) map[int64]json.RawMessage {
	out := map[int64]json.RawMessage{}
	for _, id := range []int64{p.active, p.lkg} {
		if id == 0 {
			continue
		}
		rel := "revisions/" + revisionName(id) + ".json"
		path := filepath.Join(dir, rel)
		if slices.Contains(p.restore, rel) {
			path = backupPath(path, to)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var f struct {
			Configuration json.RawMessage `json:"configuration"`
		}
		if json.Unmarshal(raw, &f) == nil && len(f.Configuration) > 0 {
			out[id] = f.Configuration
		}
	}
	return out
}

type restoreKind int

const (
	actionKeep restoreKind = iota
	actionRestore
	actionMove
)

// restoreAction decides what a restore to version `to` does with one file: a file at that version or older is kept (it is
// what the older build reads, also when an older backup says otherwise); a newer one is put back from its backup, or moved
// aside when it has none (it was made after the upgrade); a file that is gone comes back from its backup. A file that does
// not parse is put back from its backup when there is one, else kept: the migration left it as it was, and the older build
// reports it as before.
func restoreAction(path string, to int) restoreKind {
	_, berr := os.Stat(backupPath(path, to))
	hasBackup := berr == nil
	raw, err := os.ReadFile(path)
	if err != nil {
		if hasBackup {
			return actionRestore
		}
		return actionKeep
	}
	v, verr := schemaVersionOf(raw)
	switch {
	case verr == nil && v <= to:
		return actionKeep
	case hasBackup:
		return actionRestore
	case verr == nil:
		return actionMove
	}
	return actionKeep
}

// revisionIDOf returns the id of a revision or status file path relative to the store ("revisions/000042.json",
// "revisions/000042.status.json").
func revisionIDOf(rel string) (int64, bool) {
	name, ok := strings.CutPrefix(rel, "revisions/")
	if !ok {
		return 0, false
	}
	base, ok := strings.CutSuffix(name, ".status.json")
	if !ok {
		if base, ok = strings.CutSuffix(name, ".json"); !ok {
			return 0, false
		}
	}
	if base == "" || strings.Trim(base, "0123456789") != "" {
		return 0, false
	}
	id, err := strconv.ParseInt(base, 10, 64)
	if err != nil || id < 1 {
		return 0, false
	}
	return id, true
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

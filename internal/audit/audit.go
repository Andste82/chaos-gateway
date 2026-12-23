// Package audit is the append-only audit log (plan §2.16): who did what, when and through which
// channel. It is a file of JSON lines, one entry per line, flushed to disk with every entry; the
// API reads it back with cursor pagination. Secrets never enter it: callers pass what happened,
// not the request.
package audit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Andste82/chaos-gateway/internal/clock"
)

// Entry is one line of the log.
type Entry struct {
	// ID is the sequence number as a decimal string, assigned by Append; ids grow without gaps.
	ID     string    `json:"id"`
	Time   time.Time `json:"time"`
	Actor  Actor     `json:"actor"`
	Via    string    `json:"via"` // ui | api | cli | system
	Action string    `json:"action"`
	Object *Object   `json:"object,omitempty"`
	// Revision is set for entries about a revision.
	Revision int64  `json:"revision,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// Actor is who acted.
type Actor struct {
	Type string `json:"type"` // user | token | run | system
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// Object is what the action was about.
type Object struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// Log is the audit log. It is safe for concurrent use.
type Log struct {
	mu   sync.Mutex
	f    *os.File
	clk  clock.Clock
	next uint64
	// entries is the whole log in memory: the log is small (one line per administrative action).
	entries []Entry
	path    string
	// retention is how long an entry is kept (§3.6: 1 year by default, `settings.retention.audit`); zero keeps every
	// entry however old it is (the bound of max still holds).
	retention time.Duration
	// err is the error of the last failed Append, nil after a successful one (M5-04).
	err error
	// max is how many entries the log keeps (maxEntries, unless an option says otherwise).
	max int
	// bulk are the actions that happen in numbers and mean less than the rest: a log that exceeds max drops the oldest
	// of these first.
	bulk map[string]bool
}

// Option configures Open.
type Option func(*Log)

// WithRetention overrides DefaultRetention: the API passes the setting of the active configuration, tests a short
// one, and zero drops no entry for its age (a command that only appends, while the API may run with a longer one).
func WithRetention(d time.Duration) Option {
	return func(l *Log) { l.retention = d }
}

// SetRetention changes how long an entry is kept, DefaultRetention when d is not more than zero, and drops at once
// what is older (an applied revision that changed `settings.retention.audit`).
func (l *Log) SetRetention(d time.Duration) error {
	if d <= 0 {
		d = DefaultRetention
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if d == l.retention {
		return nil
	}
	l.retention = d
	if err := l.compact(); err != nil {
		l.err = err
		return err
	}
	return nil
}

// WithMaxEntries overrides maxEntries (tests use a small one).
func WithMaxEntries(n int) Option {
	return func(l *Log) { l.max = n }
}

// WithBulkActions names the actions that a caller can make in numbers (a diagnostic is one per run): when the log
// exceeds its bound they go first, so a flood of them does not push out the history of who changed what (P6-AUDIT-15).
func WithBulkActions(actions ...string) Option {
	return func(l *Log) {
		l.bulk = map[string]bool{}
		for _, a := range actions {
			l.bulk[a] = true
		}
	}
}

// DefaultRetention is §3.6's one year, used when Open is not given one.
const DefaultRetention = 365 * 24 * time.Hour

// maxEntries bounds the file: when it grows beyond, the oldest half is dropped (bulk actions first), by Append as soon
// as the bound is exceeded and at the start.
const maxEntries = 100000

// Open opens or creates the log file in dir.
func Open(dir string, c clock.Clock, opts ...Option) (*Log, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "audit.jsonl")
	l := &Log{clk: c, next: 1, path: path, retention: DefaultRetention, max: maxEntries}
	for _, o := range opts {
		o(l)
	}
	if raw, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(raw)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			var e Entry
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				continue // a torn last line after a crash
			}
			l.entries = append(l.entries, e)
		}
		_ = raw.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if l.pruneEntries() {
		if err := rewrite(path, l.entries); err != nil {
			return nil, err
		}
	}
	if n := len(l.entries); n > 0 {
		last, _ := strconv.ParseUint(l.entries[n-1].ID, 10, 64)
		l.next = last + 1
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l.f = f
	return l, nil
}

// pruneEntries drops entries older than retention and, if the log still exceeds maxEntries, the
// oldest half of what remains. It reports whether anything was dropped. Callers hold l.mu.
func (l *Log) pruneEntries() bool {
	before := len(l.entries)
	if l.retention > 0 {
		cut := l.clk.Now().Add(-l.retention)
		i := 0
		for i < len(l.entries) && l.entries[i].Time.Before(cut) {
			i++
		}
		l.entries = l.entries[i:]
	}
	if len(l.entries) > l.max {
		l.dropBulk(l.max / 2)
	}
	if len(l.entries) > l.max {
		l.entries = l.entries[len(l.entries)-l.max/2:]
	}
	return len(l.entries) != before
}

// dropBulk drops the oldest entries of the bulk actions until the log has down to keep entries or there are none
// left. Callers hold l.mu.
func (l *Log) dropBulk(keep int) {
	drop := len(l.entries) - keep
	if drop <= 0 || len(l.bulk) == 0 {
		return
	}
	kept := l.entries[:0]
	for _, e := range l.entries {
		if drop > 0 && l.bulk[e.Action] {
			drop--
			continue
		}
		kept = append(kept, e)
	}
	l.entries = kept
}

// compact prunes the log and, if that dropped anything, writes the file anew and appends to the new one from then
// on (the old file is gone once the new one replaces it). Callers hold l.mu.
func (l *Log) compact() error {
	if !l.pruneEntries() {
		return nil
	}
	if err := rewrite(l.path, l.entries); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_ = l.f.Close()
	l.f = f
	return nil
}

// Run drops entries past retention once a day, until ctx ends (§3.6: retention 1 year by default).
func (l *Log) Run(ctx context.Context) {
	t := l.clk.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C():
			l.mu.Lock()
			if err := l.compact(); err != nil {
				l.err = err
			}
			l.mu.Unlock()
		}
	}
}

func rewrite(path string, es []Entry) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	for _, e := range es {
		b, _ := json.Marshal(e)
		if _, err := f.Write(append(b, '\n')); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Close closes the file.
func (l *Log) Close() error { return l.f.Close() }

// Append adds an entry; it sets ID and Time and returns the entry as stored.
func (l *Log) Append(e Entry) (Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.ID = strconv.FormatUint(l.next, 10)
	e.Time = l.clk.Now().UTC()
	if e.Via == "" {
		e.Via = "system"
	}
	b, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	// a write or fsync failure (plan §3.11: a failing audit writer marks the API unhealthy) is kept
	// apart from a marshal error, which is the caller's bug, not the log's health
	if _, werr := l.f.Write(append(b, '\n')); werr != nil {
		l.err = werr
		return e, werr
	}
	if werr := l.f.Sync(); werr != nil {
		l.err = werr
		return e, werr
	}
	l.err = nil
	l.next++
	l.entries = append(l.entries, e)
	if len(l.entries) > l.max {
		// the entry is kept whatever the compaction does; a failing one is the health of the log, as in Run
		if cerr := l.compact(); cerr != nil {
			l.err = cerr
		}
	}
	return e, nil
}

// Err returns the error of the last failed append, or nil after a successful one (M5-04).
func (l *Log) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// Filter selects entries. Every field that is set must match.
type Filter struct {
	// Action is an action ("revision.apply") or, without a dot, a family ("revision") that matches every action of it.
	Action string
	// Actor is the actor's id or name.
	Actor     string
	ActorType string
	Via       string
	// ObjectKind and ObjectID are the object's kind and id.
	ObjectKind string
	ObjectID   string
	Revision   int64
	Since      time.Time
	Until      time.Time
}

func (f Filter) match(e Entry) bool {
	if f.Action != "" && e.Action != f.Action && (strings.Contains(f.Action, ".") || !strings.HasPrefix(e.Action, f.Action+".")) {
		return false
	}
	if f.Actor != "" && e.Actor.ID != f.Actor && e.Actor.Name != f.Actor {
		return false
	}
	if (f.ActorType != "" && e.Actor.Type != f.ActorType) || (f.Via != "" && e.Via != f.Via) || (f.Revision != 0 && e.Revision != f.Revision) {
		return false
	}
	if f.ObjectKind != "" || f.ObjectID != "" {
		if e.Object == nil || (f.ObjectKind != "" && e.Object.Kind != f.ObjectKind) || (f.ObjectID != "" && e.Object.ID != f.ObjectID) {
			return false
		}
	}
	return (f.Since.IsZero() || !e.Time.Before(f.Since)) && (f.Until.IsZero() || e.Time.Before(f.Until))
}

// All returns every entry that matches f, oldest first (the export of the log).
func (l *Log) All(f Filter) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Entry
	for _, e := range l.entries {
		if f.match(e) {
			out = append(out, e)
		}
	}
	return out
}

// List returns up to limit entries, newest first. cursor is the id of the last entry of the
// previous page ("" for the first); next is the cursor of the following page, "" at the end.
func (l *Log) List(f Filter, cursor string, limit int) (items []Entry, next string, err error) {
	before := ^uint64(0)
	if cursor != "" {
		before, err = strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			return nil, "", fmt.Errorf("invalid cursor %q", cursor)
		}
	}
	if limit <= 0 {
		limit = 100
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.entries) - 1; i >= 0; i-- {
		e := l.entries[i]
		id, _ := strconv.ParseUint(e.ID, 10, 64)
		if id >= before || !f.match(e) {
			continue
		}
		if len(items) == limit {
			return items, items[len(items)-1].ID, nil
		}
		items = append(items, e)
	}
	return items, "", nil
}

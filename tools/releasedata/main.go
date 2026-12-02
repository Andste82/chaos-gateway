// Command releasedata finishes the release data of a release (issue #179): the data directory a release's own code
// wrote through its HTTP API, which the current build has to open (internal/api/releasedata_test.go).
//
//	go run ./tools/releasedata manifest --release vX.Y.Z --commit SHA --dir DIR
//
// reads DIR/partial-manifest.json, which the generator of the release wrote (tools/releasedata/<tag>/), and writes
// DIR/manifest.json: the partial manifest, the schema versions of what the release stored and the sha256 of every
// file under DIR/data and DIR/expected, so that a change of a file of the release data is seen
// (TestTheReleaseDataIsAsItsGeneratorWroteIt). tools/releasedata/generate.sh runs it; it is not meant to be run by
// hand.
//
//	go run ./tools/releasedata record vX.Y.Z [--spec FILE] [--store-schema-version N] [--envelope FP] [--out DIR]
//
// writes the record of the stored schemas of a release, internal/api/testdata/releases/stored-schemas/vX.Y.Z.json: the
// store's schema version, the sha256 of api/openapi.yaml and the fingerprints of the schemas a stored file holds and of the
// store's envelope. It is made from the checkout before the tag (docs/release.md); deploy/release-check.sh refuses a tag
// whose record does not match, and TestTheStoredSchemasDidNotChangeSinceTheLastReleaseUnlessTheStoreSchemaVersionWentUp
// compares HEAD with the newest record. The flags make the record of a release that is published already from its own
// files (tools/releasedata/record-release.sh).
//
//	go run ./tools/releasedata fingerprint [--spec FILE]
//
// prints the fingerprints of HEAD, to see which schema changed.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/Andste82/chaos-gateway/internal/store"
)

// recordDir is where the records of the stored schemas are, relative to the root of the repository.
const recordDir = "internal/api/testdata/releases/stored-schemas"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "releasedata:", err)
		var u usageError
		if errors.As(err, &u) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

type usageError struct{ msg string }

func (u usageError) Error() string { return u.msg }

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return usageError{"usage: releasedata manifest|record|fingerprint ..."}
	}
	switch args[0] {
	case "record":
		if len(args) < 2 || !releaseTag.MatchString(args[1]) {
			return usageError{"usage: releasedata record vX.Y.Z [--spec FILE] [--store-schema-version N] [--envelope FP] [--out DIR]"}
		}
		fs := flag.NewFlagSet("record", flag.ContinueOnError)
		spec := fs.String("spec", "api/openapi.yaml", "the API spec of the release")
		version := fs.Int("store-schema-version", store.SchemaVersion, "the store's schema version of the release")
		envelope := fs.String("envelope", store.EnvelopeFingerprint(), "the fingerprint of the release's store envelope")
		dir := fs.String("out", recordDir, "the directory of the records")
		if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 0 || *version < 1 || !envelopeFP.MatchString(*envelope) {
			return usageError{"usage: releasedata record vX.Y.Z [--spec FILE] [--store-schema-version N] [--envelope sha256:HEX] [--out DIR]"}
		}
		r, err := makeRecord(args[1], *spec, *version, *envelope)
		if err != nil {
			return err
		}
		b, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(*dir, 0o755); err != nil {
			return err
		}
		path := filepath.Join(*dir, args[1]+".json")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "wrote %s (store schema version %d, %d stored schemas)\n", path, r.StoreSchemaVersion, len(r.StoredSchemas))
		return nil
	case "fingerprint":
		fs := flag.NewFlagSet("fingerprint", flag.ContinueOnError)
		spec := fs.String("spec", "api/openapi.yaml", "the API spec")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
			return usageError{"usage: releasedata fingerprint [--spec FILE]"}
		}
		r, err := makeRecord("HEAD", *spec, store.SchemaVersion, store.EnvelopeFingerprint())
		if err != nil {
			return err
		}
		names := make([]string, 0, len(r.StoredSchemas))
		for n := range r.StoredSchemas {
			names = append(names, n)
		}
		sort.Strings(names)
		_, _ = fmt.Fprintf(out, "store schema version %d\n%s %s\n", r.StoreSchemaVersion, envelopeName, r.Envelope)
		for _, n := range names {
			_, _ = fmt.Fprintf(out, "%s %s\n", n, r.StoredSchemas[n])
		}
		return nil
	case "manifest":
		fs := flag.NewFlagSet("manifest", flag.ContinueOnError)
		release := fs.String("release", "", "the release tag the data was written by")
		commit := fs.String("commit", "", "the commit of that tag")
		dir := fs.String("dir", "", "the directory the generator wrote (data/, expected/, partial-manifest.json)")
		if err := fs.Parse(args[1:]); err != nil {
			return usageError{err.Error()}
		}
		if !releaseTag.MatchString(*release) || *commit == "" || *dir == "" {
			return usageError{"usage: releasedata manifest --release vX.Y.Z --commit SHA --dir DIR"}
		}
		m, err := makeManifest(*dir, *release, *commit)
		if err != nil {
			return err
		}
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*dir, "manifest.json"), append(b, '\n'), 0o644); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "wrote %s (%d files)\n", filepath.Join(*dir, "manifest.json"), len(m["files"].(map[string]string)))
		return nil
	default:
		return usageError{fmt.Sprintf("unknown command %q", args[0])}
	}
}

// releaseTag is the form of a release tag (no pre-release: release data is written of releases only).
var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

var envelopeFP = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// makeRecord is the record of the stored schemas of a release made from its spec.
func makeRecord(release, specPath string, storeVersion int, envelope string) (storedRecord, error) {
	spec, err := os.ReadFile(specPath)
	if err != nil {
		return storedRecord{}, err
	}
	schemas, err := storedSchemas(spec)
	if err != nil {
		return storedRecord{}, fmt.Errorf("%s: %w", specPath, err)
	}
	sum := sha256.Sum256(spec)
	return storedRecord{
		Release: release, StoreSchemaVersion: storeVersion, OpenAPISHA256: hex.EncodeToString(sum[:]),
		Algorithm: fingerprintAlgorithm, StoredSchemas: schemas, Envelope: envelope,
	}, nil
}

// makeManifest is the partial manifest with the release, the commit, the schema versions and the hashes of the files.
func makeManifest(dir, release, commit string) (map[string]any, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "partial-manifest.json"))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("partial-manifest.json: %w", err)
	}
	if r, _ := m["release"].(string); r != release {
		return nil, fmt.Errorf("partial-manifest.json is of %q, not of %s", r, release)
	}
	m["commit"] = commit
	// the version of the store's files (internal/store SchemaVersion) the release wrote: the pointer's
	store, err := topLevelInt(filepath.Join(dir, "data", "revisions", "config.json"), "schema_version")
	if err != nil {
		return nil, err
	}
	m["store_schema_version"] = store
	// the version of the configuration document (Configuration.schema_version) of the active revision
	revs, _ := m["revisions"].(map[string]any)
	active, _ := revs["active"].(float64)
	if active < 1 {
		return nil, errors.New("partial-manifest.json names no active revision")
	}
	revFile := filepath.Join(dir, "data", "revisions", "revisions", fmt.Sprintf("%06d.json", int64(active)))
	var rf struct {
		Configuration struct {
			SchemaVersion int `json:"schema_version"`
		} `json:"configuration"`
	}
	b, err := os.ReadFile(revFile)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &rf); err != nil {
		return nil, fmt.Errorf("%s: %w", revFile, err)
	}
	if rf.Configuration.SchemaVersion < 1 {
		return nil, fmt.Errorf("%s: the configuration has no schema_version", revFile)
	}
	m["configuration_schema_version"] = rf.Configuration.SchemaVersion
	files := map[string]string{}
	for _, sub := range []string{"data", "expected"} {
		root := filepath.Join(dir, sub)
		if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("%s is not a regular file: the release data holds files only", p)
			}
			sum, err := fileSHA256(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			files[filepath.ToSlash(rel)] = sum
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if len(files) == 0 {
		return nil, errors.New("no files under data/ and expected/")
	}
	m["files"] = files
	return m, nil
}

func topLevelInt(path, key string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	var n int
	if err := json.Unmarshal(top[key], &n); err != nil || n < 1 {
		return 0, fmt.Errorf("%s: no %s", path, key)
	}
	return n, nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

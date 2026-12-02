package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Andste82/chaos-gateway/internal/store"
)

// writeRelease writes what a generator leaves: data/ with the store's pointer and the active revision, expected/, and
// the partial manifest.
func writeRelease(t *testing.T, release string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"data/revisions/config.json":                  `{"schema_version":1,"active":2,"next_id":3}`,
		"data/revisions/revisions/000002.json":        `{"schema_version":1,"id":2,"configuration":{"schema_version":1}}`,
		"data/revisions/revisions/000002.status.json": `{"schema_version":1,"status":"active"}`,
		"expected/state.json":                         `{"active_revision":2}`,
		"partial-manifest.json":                       `{"release":"` + release + `","revisions":{"active":2}}`,
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTheManifestHasTheSchemaVersionsAndTheHashOfEveryFile(t *testing.T) {
	dir := writeRelease(t, "v1.2.3")
	var out strings.Builder
	if err := run([]string{"manifest", "--release", "v1.2.3", "--commit", "abc", "--dir", dir}, &out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Release                    string            `json:"release"`
		Commit                     string            `json:"commit"`
		StoreSchemaVersion         int               `json:"store_schema_version"`
		ConfigurationSchemaVersion int               `json:"configuration_schema_version"`
		Files                      map[string]string `json:"files"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Release != "v1.2.3" || m.Commit != "abc" || m.StoreSchemaVersion != 1 || m.ConfigurationSchemaVersion != 1 {
		t.Errorf("%+v", m)
	}
	sum := sha256.Sum256([]byte(`{"active_revision":2}`))
	if len(m.Files) != 4 || m.Files["expected/state.json"] != hex.EncodeToString(sum[:]) {
		t.Errorf("files %v", m.Files)
	}
	if _, ok := m.Files["partial-manifest.json"]; ok {
		t.Error("the partial manifest is no file of the release data")
	}
}

func TestTheManifestRefusesTheDataOfAnotherReleaseOrALink(t *testing.T) {
	dir := writeRelease(t, "v1.2.3")
	if err := run([]string{"manifest", "--release", "v1.2.4", "--commit", "abc", "--dir", dir}, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "not of v1.2.4") {
		t.Errorf("another release: %v", err)
	}
	if err := os.Symlink("state.json", filepath.Join(dir, "expected", "link.json")); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"manifest", "--release", "v1.2.3", "--commit", "abc", "--dir", dir}, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a link: %v", err)
	}
}

func TestTheManifestTakesOnlyAReleaseTag(t *testing.T) {
	dir := writeRelease(t, "v1.2.3-rc.1")
	err := run([]string{"manifest", "--release", "v1.2.3-rc.1", "--commit", "abc", "--dir", dir}, &strings.Builder{})
	var u usageError
	if !errors.As(err, &u) {
		t.Errorf("a pre-release: %v", err)
	}
}

// specWith is a small spec: the three roots, what they name, and one schema nothing names.
func specWith(t *testing.T, extra string) []byte {
	t.Helper()
	return []byte(`openapi: 3.0.3
components:
  schemas:
    Configuration:
      type: object
      description: the configuration
      properties:
        schema_version: {type: integer, enum: [1]}
        networks:
          type: array
          items: {$ref: '#/components/schemas/Network'}
    Network:
      oneOf:
        - $ref: '#/components/schemas/Lan'
      discriminator:
        propertyName: type
        mapping:
          lan: '#/components/schemas/Lan'
          wireguard: '#/components/schemas/WireGuard'
    Lan:
      type: object
      properties:
        type: {type: string}
        mtu: {type: integer, default: 1500, example: 1400}
    WireGuard:
      type: object
      properties:
        type: {type: string}
    Actor:
      type: object
      properties:
        id: {type: string}
    RevisionStatus:
      type: string
      enum: [candidate, active]
    NotStored:
      type: object
` + extra)
}

func mustStoredSchemas(t *testing.T, spec []byte) map[string]string {
	t.Helper()
	m, err := storedSchemas(spec)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTheStoredSchemasAreTheClosureOfTheConfigurationTheActorAndTheRevisionStatus(t *testing.T) {
	got := mustStoredSchemas(t, specWith(t, ""))
	var names []string
	for n := range got {
		names = append(names, n)
	}
	sort.Strings(names)
	if want := []string{"Actor", "Configuration", "Lan", "Network", "RevisionStatus", "WireGuard"}; !reflect.DeepEqual(names, want) {
		t.Errorf("stored schemas %v, want %v", names, want)
	}
	if _, err := storedSchemas([]byte("components: {schemas: {Configuration: {type: object}}}")); err == nil {
		t.Error("a spec without the actor and the revision status was taken")
	}
}

// WireGuard is named only by the discriminator's mapping, not by a $ref: a configuration can hold it all the same.
func TestASchemaNamedOnlyByADiscriminatorMappingIsAStoredSchema(t *testing.T) {
	got := mustStoredSchemas(t, specWith(t, ""))
	if got["WireGuard"] == "" {
		t.Fatal("WireGuard is not a stored schema")
	}
	changed := mustStoredSchemas(t, bytes.Replace(specWith(t, ""), []byte("    WireGuard:\n      type: object\n      properties:\n        type: {type: string}\n"),
		[]byte("    WireGuard:\n      type: object\n      properties:\n        type: {type: string}\n        mtu: {type: integer}\n"), 1))
	if changed["WireGuard"] == got["WireGuard"] {
		t.Error("a new property of WireGuard does not change its fingerprint")
	}
}

func TestADescriptionOrAnExampleIsNoChangeOfAStoredSchema(t *testing.T) {
	base := mustStoredSchemas(t, specWith(t, ""))
	for name, edit := range map[string][2]string{
		"a description of the schema":   {"      description: the configuration\n", "      description: the whole configuration of the gateway\n"},
		"an example of a property":      {"example: 1400}", "example: 9000}"},
		"a title and a deprecated flag": {"        mtu: {type: integer, default: 1500, example: 1400}", "        mtu: {type: integer, default: 1500, title: MTU, deprecated: false}"},
		"a schema nothing stores":       {"    NotStored:\n      type: object\n", "    NotStored:\n      type: string\n"},
	} {
		got := mustStoredSchemas(t, bytes.Replace(specWith(t, ""), []byte(edit[0]), []byte(edit[1]), 1))
		if !bytes.Contains(specWith(t, ""), []byte(edit[0])) {
			t.Fatalf("%s: the spec has no %q", name, edit[0])
		}
		if !reflect.DeepEqual(got, base) {
			t.Errorf("%s changed a fingerprint", name)
		}
	}
}

// "description" is an annotation of a schema, but a property may be called description too: that one is part of the schema.
func TestAPropertyNamedDescriptionIsPartOfTheStoredSchema(t *testing.T) {
	base := mustStoredSchemas(t, specWith(t, ""))
	got := mustStoredSchemas(t, bytes.Replace(specWith(t, ""), []byte("        id: {type: string}\n"), []byte("        id: {type: string}\n        description: {type: string}\n"), 1))
	if got["Actor"] == base["Actor"] {
		t.Error("a new property named description does not change the fingerprint of the actor")
	}
}

func TestANewPropertyAnEnumValueOrADefaultIsAChangeOfAStoredSchema(t *testing.T) {
	base := mustStoredSchemas(t, specWith(t, ""))
	for name, edit := range map[string][3]string{
		"a new property":      {"Actor", "        id: {type: string}\n", "        id: {type: string}\n        name: {type: string}\n"},
		"a new enum value":    {"RevisionStatus", "enum: [candidate, active]", "enum: [candidate, active, archived]"},
		"another default":     {"Lan", "default: 1500", "default: 1420"},
		"a new format":        {"Actor", "id: {type: string}", "id: {type: string, format: uuid}"},
		"another version":     {"Configuration", "enum: [1]", "enum: [1, 2]"},
		"an item of the list": {"Network", "        - $ref: '#/components/schemas/Lan'\n", "        - $ref: '#/components/schemas/Lan'\n        - $ref: '#/components/schemas/WireGuard'\n"},
	} {
		got := mustStoredSchemas(t, bytes.Replace(specWith(t, ""), []byte(edit[1]), []byte(edit[2]), 1))
		if got[edit[0]] == base[edit[0]] {
			t.Errorf("%s does not change the fingerprint of %s", name, edit[0])
		}
	}
}

// The decision of the check, on records made up for it.
func TestTheStoredSchemaCheckWantsAHigherStoreSchemaVersionForAChangedSchema(t *testing.T) {
	last := storedRecord{Release: "v1.1.0", StoreSchemaVersion: 2, Algorithm: fingerprintAlgorithm,
		StoredSchemas: map[string]string{"Configuration": "sha256:a", "Fault": "sha256:b"}, Envelope: "sha256:e"}
	same := map[string]string{"Configuration": "sha256:a", "Fault": "sha256:b"}
	changed := map[string]string{"Configuration": "sha256:a", "Fault": "sha256:c", "TimeFault": "sha256:d"}
	reason := "v1.1.0 ignores the new member: it decodes the fault without DisallowUnknownFields"
	for name, tt := range map[string]struct {
		cur       map[string]string
		envelope  string
		version   int
		overrides []compatibleChange
		want      []string // in the problems, in this order; none: no problem
	}{
		"nothing changed":                    {same, "sha256:e", 2, nil, nil},
		"a schema changed":                   {changed, "sha256:e", 2, nil, []string{"store.SchemaVersion is still 2", "Fault sha256:c", "TimeFault (new)", "If v1.1.0 is not released yet", "record it again from this checkout instead (go run ./tools/releasedata record v1.1.0", "Otherwise raise store.SchemaVersion", "compatible-schema-changes.json if v1.1.0 reads it"}},
		"the envelope changed":               {same, "sha256:f", 2, nil, []string{"(envelope) sha256:f"}},
		"a schema is no longer stored":       {map[string]string{"Configuration": "sha256:a"}, "sha256:e", 2, nil, []string{"Fault (no longer stored)"}},
		"the version went up":                {changed, "sha256:f", 3, nil, nil},
		"the version went down":              {same, "sha256:e", 1, nil, []string{"never goes down"}},
		"an override covers it":              {map[string]string{"Configuration": "sha256:a", "Fault": "sha256:c"}, "sha256:e", 2, []compatibleChange{{"v1.1.0", "Fault", "sha256:c", reason}}, nil},
		"an override of another change":      {map[string]string{"Configuration": "sha256:a", "Fault": "sha256:x"}, "sha256:e", 2, []compatibleChange{{"v1.1.0", "Fault", "sha256:c", reason}}, []string{"Fault sha256:x", "matches no change since v1.1.0"}},
		"an override of an older release":    {map[string]string{"Configuration": "sha256:a", "Fault": "sha256:c"}, "sha256:e", 2, []compatibleChange{{"v1.0.0", "Fault", "sha256:c", reason}}, []string{"Fault sha256:c", "matches no change since v1.1.0"}},
		"an override without a reason":       {map[string]string{"Configuration": "sha256:a", "Fault": "sha256:c"}, "sha256:e", 2, []compatibleChange{{"v1.1.0", "Fault", "sha256:c", ""}}, []string{"gives no reason"}},
		"an override after a higher version": {changed, "sha256:e", 3, []compatibleChange{{"v1.1.0", "Fault", "sha256:c", reason}}, []string{"empty it"}},
	} {
		problems := strings.Join(storedSchemaProblems(last, tt.cur, tt.envelope, tt.version, tt.overrides), "\n")
		if len(tt.want) == 0 && problems != "" {
			t.Errorf("%s: %s", name, problems)
		}
		rest := problems
		for _, w := range tt.want {
			i := strings.Index(rest, w)
			if i < 0 {
				t.Errorf("%s: %q is not in (or not in this order):\n%s", name, w, problems)
				break
			}
			rest = rest[i+len(w):]
		}
	}
	if p := storedSchemaProblems(storedRecord{Release: "v1.1.0", Algorithm: 99}, same, "sha256:e", 2, nil); len(p) != 1 || !strings.Contains(p[0], "algorithm 99") {
		t.Errorf("a record of another algorithm: %v", p)
	}
}

// The check on the repository, on every pull request: what api/openapi.yaml and the store's envelope say a revision file holds
// is what the newest release stored, unless store.SchemaVersion went up since (with a migration) or an entry of
// compatible-schema-changes.json says the release reads the change.
func TestTheStoredSchemasDidNotChangeSinceTheLastReleaseUnlessTheStoreSchemaVersionWentUp(t *testing.T) {
	root := filepath.Join("..", "..")
	records, err := readRecords(filepath.Join(root, filepath.FromSlash(recordDir)))
	if err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 {
		t.Fatal("there is no record of the stored schemas of a release (v1.0.0's is always there)")
	}
	last := records[len(records)-1]
	spec, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cur, err := storedSchemas(spec)
	if err != nil {
		t.Fatal(err)
	}
	overrides, err := readOverrides(filepath.Join(root, "internal", "api", "testdata", "releases", "compatible-schema-changes.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range storedSchemaProblems(last, cur, store.EnvelopeFingerprint(), store.SchemaVersion, overrides) {
		t.Error(p)
	}
	// and the check sees the changes there are: with the version of the release, HEAD's schemas would be refused when they differ
	if !reflect.DeepEqual(cur, last.StoredSchemas) || store.EnvelopeFingerprint() != last.Envelope {
		if p := storedSchemaProblems(last, cur, store.EnvelopeFingerprint(), last.StoreSchemaVersion, nil); len(p) == 0 {
			t.Errorf("the stored schemas differ from %s's, and the check would not have asked for a higher store schema version", last.Release)
		}
	}
}

func TestTheRecordOfEveryReleaseIsComplete(t *testing.T) {
	records, err := readRecords(filepath.Join("..", "..", filepath.FromSlash(recordDir)))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if !releaseTag.MatchString(r.Release) || r.StoreSchemaVersion < 1 || r.Algorithm != fingerprintAlgorithm || len(r.OpenAPISHA256) != 64 ||
			!envelopeFP.MatchString(r.Envelope) || len(r.StoredSchemas) == 0 {
			t.Errorf("the record of %s is incomplete: %+v", r.Release, r)
		}
		for _, root := range storedRoots {
			if r.StoredSchemas[root] == "" {
				t.Errorf("the record of %s lacks %s", r.Release, root)
			}
		}
	}
	for i := 1; i < len(records); i++ {
		if records[i].StoreSchemaVersion < records[i-1].StoreSchemaVersion {
			t.Errorf("the store schema version went down from %s to %s", records[i-1].Release, records[i].Release)
		}
	}
}

// `record` writes what the check and release-check.sh read: the spec's hash, the store's version and the fingerprints.
func TestARecordHoldsTheHashOfTheSpecTheStoreSchemaVersionAndTheFingerprints(t *testing.T) {
	dir := t.TempDir()
	spec := filepath.Join(dir, "openapi.yaml")
	if err := os.WriteFile(spec, specWith(t, ""), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := run([]string{"record", "v1.2.3", "--spec", spec, "--out", filepath.Join(dir, "records")}, &out); err != nil {
		t.Fatal(err)
	}
	records, err := readRecords(filepath.Join(dir, "records"))
	if err != nil || len(records) != 1 {
		t.Fatalf("%v %v", records, err)
	}
	r := records[0]
	sum := sha256.Sum256(specWith(t, ""))
	if r.Release != "v1.2.3" || r.StoreSchemaVersion != store.SchemaVersion || r.Envelope != store.EnvelopeFingerprint() ||
		r.OpenAPISHA256 != hex.EncodeToString(sum[:]) || !reflect.DeepEqual(r.StoredSchemas, mustStoredSchemas(t, specWith(t, ""))) {
		t.Errorf("%+v", r)
	}
	for _, args := range [][]string{{"record"}, {"record", "v1.2.3-rc.1"}, {"record", "v1.2.3", "--envelope", "x"}, {"record", "v1.2.3", "--store-schema-version", "0"}} {
		var u usageError
		if err := run(args, &strings.Builder{}); !errors.As(err, &u) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestReleasesAreOrderedByTheirNumbers(t *testing.T) {
	tags := []string{"v1.10.0", "v1.2.0", "v1.0.0", "v2.0.0", "v1.2.10", "v1.2.9"}
	sort.Slice(tags, func(i, j int) bool { return semverLess(tags[i], tags[j]) })
	if want := []string{"v1.0.0", "v1.2.0", "v1.2.9", "v1.2.10", "v1.10.0", "v2.0.0"}; !reflect.DeepEqual(tags, want) {
		t.Errorf("%v", tags)
	}
}

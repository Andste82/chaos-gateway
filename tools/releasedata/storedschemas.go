package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file is the check that the stored schemas did not change since the last release unless the store's schema version went
// up (plan D41, docs/development.md "Upgrades and schema versions"). What a revision file holds is described by
// api/openapi.yaml: the configuration, the actor that made the revision, and the statuses of the status file. A change of one of
// those schemas, or of the envelope the store wraps around them (store.EnvelopeFingerprint), can make the files unreadable for
// the release before; then store.SchemaVersion must go up, with a migration, so that the older build refuses the files cleanly
// instead of misreading them.

// storedRoots are the schemas of the spec whose values a file of the store holds.
var storedRoots = []string{"Configuration", "Actor", "RevisionStatus"}

// annotations are the members of a schema object that do not change what a value may be.
var annotations = map[string]bool{"description": true, "example": true, "examples": true, "title": true, "externalDocs": true, "deprecated": true}

// fingerprintAlgorithm is the version of storedSchemas' normalization: a record of another algorithm cannot be compared.
const fingerprintAlgorithm = 1

var schemaRef = regexp.MustCompile(`^#/components/schemas/([A-Za-z0-9_.-]+)$`)

// storedSchemas returns the fingerprint of every schema a stored file can hold: the roots and every schema they name through
// $ref or a discriminator's mapping, recursively. A fingerprint is the sha256 of the schema's canonical JSON without its
// annotations, so a new description is no change and a new property, enum value, default or format is.
func storedSchemas(spec []byte) (map[string]string, error) {
	var doc struct {
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(spec, &doc); err != nil {
		return nil, err
	}
	schemas := doc.Components.Schemas
	out := map[string]string{}
	todo := append([]string(nil), storedRoots...)
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		if _, done := out[name]; done {
			continue
		}
		s, ok := schemas[name]
		if !ok {
			return nil, fmt.Errorf("the spec has no schema %s", name)
		}
		norm := normalizeSchema(s)
		raw, err := json.Marshal(norm)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		sum := sha256.Sum256(raw)
		out[name] = "sha256:" + hex.EncodeToString(sum[:])
		todo = append(todo, referencedSchemas(s)...)
	}
	return out, nil
}

// normalizeSchema drops the annotations of a schema object and of the schema objects inside it; property names, enum values
// and every other member stay as they are.
func normalizeSchema(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for k, val := range m {
		switch {
		case annotations[k]:
		case k == "properties":
			props := map[string]any{}
			if pm, ok := val.(map[string]any); ok {
				for name, p := range pm {
					props[name] = normalizeSchema(p)
				}
			}
			out[k] = props
		case k == "items" || k == "additionalProperties" || k == "not":
			out[k] = normalizeSchema(val)
		case k == "allOf" || k == "oneOf" || k == "anyOf":
			list, _ := val.([]any)
			norm := make([]any, len(list))
			for i, s := range list {
				norm[i] = normalizeSchema(s)
			}
			out[k] = norm
		default:
			out[k] = val
		}
	}
	return out
}

// referencedSchemas lists the schemas a schema names: every $ref and every value of a discriminator's mapping.
func referencedSchemas(v any) []string {
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, val := range t {
				if s, ok := val.(string); ok && k == "$ref" {
					if m := schemaRef.FindStringSubmatch(s); m != nil {
						out = append(out, m[1])
					}
				}
				if k == "discriminator" {
					if d, ok := val.(map[string]any); ok {
						if mapping, ok := d["mapping"].(map[string]any); ok {
							for _, target := range mapping {
								if s, ok := target.(string); ok {
									if m := schemaRef.FindStringSubmatch(s); m != nil {
										out = append(out, m[1])
									}
								}
							}
						}
					}
				}
				walk(val)
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	sort.Strings(out)
	return out
}

// storedRecord is what a release stored: internal/api/testdata/releases/stored-schemas/<tag>.json, written before the tag
// (`go run ./tools/releasedata record <tag>`), checked by deploy/release-check.sh.
type storedRecord struct {
	Release            string            `json:"release"`
	StoreSchemaVersion int               `json:"store_schema_version"`
	OpenAPISHA256      string            `json:"openapi_sha256"`
	Algorithm          int               `json:"algorithm"`
	StoredSchemas      map[string]string `json:"stored_schemas"`
	Envelope           string            `json:"envelope"`
}

// compatibleChange accepts one stored schema at one fingerprint since a release without a higher store schema version: the
// change is one the release reads (a reviewer says why). envelopeName stands for the envelope.
type compatibleChange struct {
	Since       string `json:"since"`
	Schema      string `json:"schema"`
	Fingerprint string `json:"fingerprint"`
	Reason      string `json:"reason"`
}

const envelopeName = "(envelope)"

// storedSchemaProblems compares what HEAD stores with the record of the last release and returns what is wrong, empty when
// nothing is.
func storedSchemaProblems(last storedRecord, cur map[string]string, envelope string, storeVersion int, overrides []compatibleChange) []string {
	var problems []string
	if last.Algorithm != fingerprintAlgorithm {
		return []string{fmt.Sprintf("the record of %s has algorithm %d, this check computes %d: record it again", last.Release, last.Algorithm, fingerprintAlgorithm)}
	}
	if storeVersion < last.StoreSchemaVersion {
		return []string{fmt.Sprintf("store.SchemaVersion is %d, below the %d of %s: a schema version never goes down", storeVersion, last.StoreSchemaVersion, last.Release)}
	}
	accepted := map[string]compatibleChange{}
	for _, o := range overrides {
		if o.Reason == "" {
			problems = append(problems, fmt.Sprintf("compatible-schema-changes.json: the entry of %s since %s gives no reason", o.Schema, o.Since))
		}
		accepted[o.Schema+"@"+o.Fingerprint] = o
	}
	used := map[string]bool{}
	var changed []string
	all := map[string]string{envelopeName: envelope}
	for k, v := range cur {
		all[k] = v
	}
	was := map[string]string{envelopeName: last.Envelope}
	for k, v := range last.StoredSchemas {
		was[k] = v
	}
	names := map[string]bool{}
	for k := range all {
		names[k] = true
	}
	for k := range was {
		names[k] = true
	}
	sorted := make([]string, 0, len(names))
	for k := range names {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		if all[name] == was[name] {
			continue
		}
		key := name + "@" + all[name]
		if o, ok := accepted[key]; ok && o.Since == last.Release {
			used[key] = true
			continue
		}
		switch {
		case was[name] == "":
			changed = append(changed, name+" (new)")
		case all[name] == "":
			changed = append(changed, name+" (no longer stored)")
		default:
			changed = append(changed, name+" "+all[name])
		}
	}
	if storeVersion == last.StoreSchemaVersion {
		if len(changed) > 0 {
			problems = append(problems, fmt.Sprintf("the stored schemas changed since %s, and store.SchemaVersion is still %d: %s. If %s is not released yet (its record was made for a candidate, and the release is not tagged), record it again from this checkout instead (go run ./tools/releasedata record %s, docs/release.md): its users never had the old schemas. Otherwise raise store.SchemaVersion with a migration (docs/development.md, \"Upgrades and schema versions\"), or add an entry to compatible-schema-changes.json if %s reads it",
				last.Release, storeVersion, strings.Join(changed, ", "), last.Release, last.Release, last.Release))
		}
		for key, o := range accepted {
			if !used[key] {
				problems = append(problems, fmt.Sprintf("compatible-schema-changes.json: the entry of %s at %s since %s matches no change since %s: remove it", o.Schema, o.Fingerprint, o.Since, last.Release))
			}
		}
	} else if len(overrides) > 0 {
		problems = append(problems, fmt.Sprintf("compatible-schema-changes.json has entries, but store.SchemaVersion went up since %s (%d to %d) and covers every change: empty it", last.Release, last.StoreSchemaVersion, storeVersion))
	}
	return problems
}

// readRecords reads the records of the stored schemas in dir, sorted by release version.
func readRecords(dir string) ([]storedRecord, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "v*.json"))
	if err != nil {
		return nil, err
	}
	var out []storedRecord
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var r storedRecord
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if r.Release+".json" != filepath.Base(p) {
			return nil, fmt.Errorf("%s is the record of %q", p, r.Release)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return semverLess(out[i].Release, out[j].Release) })
	return out, nil
}

// semverLess compares two release tags vMAJOR.MINOR.PATCH by their numbers.
func semverLess(a, b string) bool {
	pa, pb := semverParts(a), semverParts(b)
	for i := range 3 {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func semverParts(tag string) [3]int {
	var out [3]int
	for i, p := range strings.SplitN(strings.TrimPrefix(tag, "v"), ".", 3) {
		out[i], _ = strconv.Atoi(p)
	}
	return out
}

func readOverrides(path string) ([]compatibleChange, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []compatibleChange
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

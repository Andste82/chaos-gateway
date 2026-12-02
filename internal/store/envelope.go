package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// EnvelopeFingerprint is a fingerprint of what the files of the store hold around the configuration: the fields, JSON names
// and types of the pointer, the revision file and the status file, and the statuses a status file can say. The record of
// the stored schemas of each release holds it (tools/releasedata, plan D41): a change of it since the last release needs a
// higher SchemaVersion, because the older build might not read the files. The configuration and the actor are fingerprinted
// from api/openapi.yaml, so here they are leaves.
func EnvelopeFingerprint() string {
	return envelopeFingerprint(
		[]reflect.Type{reflect.TypeOf(state{}), reflect.TypeOf(revisionFile{}), reflect.TypeOf(statusFile{})},
		[]string{StatusCandidate, StatusPendingConfirm, StatusActive, StatusSuperseded, StatusRolledBack},
	)
}

// envelopeLeaves are types the fingerprint names without looking inside.
var envelopeLeaves = map[reflect.Type]bool{
	reflect.TypeOf(time.Time{}):           true,
	reflect.TypeOf(json.RawMessage{}):     true,
	reflect.TypeOf(model.Actor{}):         true,
	reflect.TypeOf(model.Configuration{}): true,
}

func envelopeFingerprint(types []reflect.Type, statuses []string) string {
	var b strings.Builder
	for _, t := range types {
		fmt.Fprintf(&b, "%s = ", t.Name())
		writeEnvelopeType(&b, t, map[reflect.Type]bool{})
		b.WriteString("\n")
	}
	sorted := append([]string(nil), statuses...)
	sort.Strings(sorted)
	fmt.Fprintf(&b, "statuses = %s\n", strings.Join(sorted, ","))
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func writeEnvelopeType(b *strings.Builder, t reflect.Type, seen map[reflect.Type]bool) {
	if envelopeLeaves[t] {
		b.WriteString(t.String())
		return
	}
	switch t.Kind() {
	case reflect.Pointer:
		b.WriteString("*")
		writeEnvelopeType(b, t.Elem(), seen)
	case reflect.Slice:
		b.WriteString("[]")
		writeEnvelopeType(b, t.Elem(), seen)
	case reflect.Map:
		b.WriteString("map[" + t.Key().String() + "]")
		writeEnvelopeType(b, t.Elem(), seen)
	case reflect.Struct:
		if seen[t] {
			b.WriteString(t.String())
			return
		}
		seen[t] = true
		b.WriteString("{")
		for i := range t.NumField() {
			f := t.Field(i)
			fmt.Fprintf(b, "%s %q ", f.Name, f.Tag.Get("json"))
			writeEnvelopeType(b, f.Type, seen)
			b.WriteString(";")
		}
		b.WriteString("}")
		delete(seen, t)
	default:
		b.WriteString(t.Kind().String())
	}
}

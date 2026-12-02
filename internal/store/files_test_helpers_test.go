package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"testing"
)

func sha256Sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// fileVersion is how a file of this build names its schema version at the top, the text the tests replace to make a file of
// another version. The configuration inside a revision file has a schema_version of its own, further down and indented.
var fileVersion = fmt.Sprintf(`"schema_version": %d`, SchemaVersion)

// setSchemaVersion sets the top-level schema version of a file of the store from `from` to `to` and changes no other byte.
func setSchemaVersion(t *testing.T, path string, from, to int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := setTopLevelInt(raw, "schema_version", int64(from), int64(to))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if err := os.WriteFile(path, out, 0o640); err != nil {
		t.Fatal(err)
	}
}

package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadMapDoesNotMutateEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	content := "# comment\nexport FOO_READMAP_A=\"one two\"\nFOO_READMAP_B='three'\nFOO_READMAP_EMPTY=\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FOO_READMAP_A", "")
	if err := os.Unsetenv("FOO_READMAP_A"); err != nil {
		t.Fatal(err)
	}
	m, err := ReadMap(path)
	if err != nil {
		t.Fatalf("ReadMap: %v", err)
	}
	if m["FOO_READMAP_A"] != "one two" || m["FOO_READMAP_B"] != "three" {
		t.Fatalf("map = %#v", m)
	}
	if _, ok := m["FOO_READMAP_EMPTY"]; ok {
		t.Fatalf("empty value should be skipped: %#v", m)
	}
	if _, ok := os.LookupEnv("FOO_READMAP_A"); ok {
		t.Fatal("ReadMap must not set process env")
	}
}

func TestReadMapErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("BAD LINE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMap(path); err == nil || strings.Contains(err.Error(), "BAD LINE") {
		t.Fatalf("expected safe parse error, got %v", err)
	}
	if _, err := ReadMap(filepath.Join(t.TempDir(), "missing.env")); err == nil {
		t.Fatal("missing file must fail")
	}
}

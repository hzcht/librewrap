package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "# comment\nFOO_TEST_A=one\n\nexport FOO_TEST_B=\"two words\"\r\nFOO_TEST_C='three'\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"FOO_TEST_A", "FOO_TEST_B", "FOO_TEST_C"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
		t.Cleanup(func() {
			if err := os.Unsetenv(key); err != nil {
				t.Errorf("cleanup unset %s: %v", key, err)
			}
		})
	}
	if err := Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := os.Getenv("FOO_TEST_A"); got != "one" {
		t.Fatalf("A = %q", got)
	}
	if got := os.Getenv("FOO_TEST_B"); got != "two words" {
		t.Fatalf("B = %q", got)
	}
	if got := os.Getenv("FOO_TEST_C"); got != "three" {
		t.Fatalf("C = %q", got)
	}
}

func TestLoadInvalidLineDoesNotLeakValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("NO_EQUALS_SECRET_VALUE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Load(path)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaked value: %v", err)
	}
}

func TestLoadRejectsInvalidNameAndMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("1BAD=value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Load(path); err == nil || !strings.Contains(err.Error(), "invalid variable name") {
		t.Fatalf("expected invalid name error, got %v", err)
	}
	if err := Load(filepath.Join(t.TempDir(), "missing.env")); err == nil {
		t.Fatal("missing env file must fail")
	}
}

func TestLoadKeepsExistingEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("FOO_TEST_KEEP=fromfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FOO_TEST_KEEP", "fromenv")
	if err := Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := os.Getenv("FOO_TEST_KEEP"); got != "fromenv" {
		t.Fatalf("existing env overwritten: %q", got)
	}
}

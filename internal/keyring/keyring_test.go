package keyring

import (
	"strings"
	"testing"
)

func TestParseRef(t *testing.T) {
	cases := []struct {
		ref     string
		service string
		account string
		wantErr string
	}{
		{"keyring:librewrap/redmadrouter", "librewrap", "redmadrouter", ""},
		{"keyring:my-service/key.v1", "my-service", "key.v1", ""},
		{"keyring:single", "librewrap", "single", ""},
		{"keyring:", "", "", "empty"},
		{"keyring:a b/c", "", "", "whitespace"},
		{"keyring:a/b/c", "", "", "invalid"},
		{"env:NAME", "", "", "not a keyring"},
	}
	for _, tc := range cases {
		service, account, err := parseRef(tc.ref)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("parseRef(%q) err = %v, want substring %q", tc.ref, err, tc.wantErr)
			}
			continue
		}
		if err != nil || service != tc.service || account != tc.account {
			t.Fatalf("parseRef(%q) = %q/%q err=%v", tc.ref, service, account, err)
		}
	}
	if !IsRef("keyring:librewrap/x") || IsRef("${ENV}") {
		t.Fatal("IsRef classification mismatch")
	}
}

func TestResolveUsesPlatformReaderAndRejectsEmpty(t *testing.T) {
	old := readSecret
	defer func() { readSecret = old }()
	readSecret = func(service, account string) (string, error) {
		if service != "librewrap" || account != "p1" {
			t.Fatalf("reader called with %q/%q", service, account)
		}
		return "secret-value", nil
	}
	got, err := Resolve("keyring:librewrap/p1")
	if err != nil || got != "secret-value" {
		t.Fatalf("Resolve = %q err=%v", got, err)
	}
	readSecret = func(string, string) (string, error) { return "   ", nil }
	if _, err := Resolve("keyring:librewrap/p1"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty secret err = %v", err)
	}
}

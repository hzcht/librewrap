//go:build windows

package keyring

import "testing"

func TestWindowsKeyringBackendIsAvailable(t *testing.T) {
	if err := platformAvailable(); err != nil {
		t.Fatalf("advapi32 CredReadW should be available on Windows: %v", err)
	}
}

func TestWindowsKeyringMissingEntryErrors(t *testing.T) {
	if _, err := platformReadSecret("librewrap-test", "definitely-missing-entry"); err == nil {
		t.Fatal("missing credential must return an error")
	}
}

//go:build darwin

package keyring

import (
	"fmt"
	"os/exec"
	"strings"
)

func platformAvailable() error {
	if _, err := exec.LookPath("security"); err != nil {
		return fmt.Errorf("security command not found: %w", err)
	}
	return nil
}

func platformReadSecret(service, account string) (string, error) {
	if err := platformAvailable(); err != nil {
		return "", err
	}
	// #nosec G204 -- fixed security executable; service/account are validated [A-Za-z0-9._-]+ and passed as argv without a shell.
	out, err := exec.Command("security", "find-generic-password", "-s", service, "-a", account, "-w").Output()
	if err != nil {
		return "", fmt.Errorf("security find-generic-password: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

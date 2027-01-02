//go:build linux

package keyring

import (
	"fmt"
	"os/exec"
	"strings"
)

func platformAvailable() error {
	if _, err := exec.LookPath("secret-tool"); err != nil {
		return fmt.Errorf("secret-tool command not found: %w", err)
	}
	return nil
}

func platformReadSecret(service, account string) (string, error) {
	if err := platformAvailable(); err != nil {
		return "", err
	}
	out, err := exec.Command("secret-tool", "lookup", "service", service, "account", account).Output()
	if err != nil {
		return "", fmt.Errorf("secret-tool lookup: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

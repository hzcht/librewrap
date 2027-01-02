// Package keyring resolves API keys stored in the operating system credential
// store. Config files keep only "keyring:service/account" references; secret
// values are read at config load and never logged or written to disk by librewrap.
package keyring

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Prefix marks a config secret reference stored in the OS keyring.
const Prefix = "keyring:"

var partPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// IsRef reports whether raw is a keyring reference.
func IsRef(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), Prefix)
}

func parseRef(ref string) (service, account string, err error) {
	raw := strings.TrimSpace(ref)
	if !strings.HasPrefix(raw, Prefix) {
		return "", "", errors.New("not a keyring reference")
	}
	rest := strings.TrimSpace(strings.TrimPrefix(raw, Prefix))
	if rest == "" {
		return "", "", errors.New("keyring reference is empty")
	}
	if strings.ContainsAny(rest, " \t\r\n") {
		return "", "", errors.New("keyring reference must not contain whitespace")
	}
	service, account, found := strings.Cut(rest, "/")
	if !found {
		service, account = "librewrap", rest
	}
	if !partPattern.MatchString(service) || !partPattern.MatchString(account) {
		return "", "", fmt.Errorf("invalid keyring reference %q", ref)
	}
	return service, account, nil
}

// readSecret is injectable for tests on platforms without a real keyring entry.
var readSecret = platformReadSecret

// Resolve reads the secret for a keyring:service/account reference.
func Resolve(ref string) (string, error) {
	service, account, err := parseRef(ref)
	if err != nil {
		return "", err
	}
	val, err := readSecret(service, account)
	if err != nil {
		return "", fmt.Errorf("keyring lookup %s/%s: %w", service, account, err)
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("keyring entry %s/%s is empty", service, account)
	}
	return val, nil
}

// Available reports whether the platform keyring backend can be invoked.
func Available() error {
	return platformAvailable()
}

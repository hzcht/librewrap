//go:build !windows && !darwin && !linux

package keyring

import "errors"

func platformAvailable() error {
	return errors.New("OS keyring is not supported on this platform")
}

func platformReadSecret(string, string) (string, error) {
	return "", platformAvailable()
}

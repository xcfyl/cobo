//go:build !darwin

package credentials

import "errors"

type Keychain struct{}

func (Keychain) Set(string, string) error {
	return errors.New("credential storage currently requires macOS Keychain")
}
func (Keychain) Get(string) (string, error) {
	return "", errors.New("credential storage currently requires macOS Keychain")
}

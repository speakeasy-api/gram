// Package contentmactest provides a fixed content MAC keyring for tests.
package contentmactest

// Keyring has two versions, v2 current, so tests can tell current hashes from
// ones made under an older pepper. Its keys are fixed, not secret.
type Keyring struct{}

func (Keyring) CurrentVersion() string { return "v2" }

func (Keyring) Versions() []string { return []string{"v1", "v2"} }

func (Keyring) DeriveKey(version, info, organizationID string) ([]byte, error) {
	return []byte(version + "\x00" + info + "\x00" + organizationID), nil
}

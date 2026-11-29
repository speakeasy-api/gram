//go:build !linux

package isolation

// SetNonDumpable is a no-op off Linux. The runner images are Linux-only; other
// platforms run the runner only for local development.
func SetNonDumpable() error { return nil }

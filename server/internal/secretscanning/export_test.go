package secretscanning

import "time"

// SetClock replaces the verifier's clock in tests.
func SetClock(v *Verifier, now func() time.Time) { v.now = now }

// SetStoreDeadline shortens the signing key write deadline in tests.
func SetStoreDeadline(v *Verifier, d time.Duration) { v.storeDeadline = d }

const (
	DefaultKeysMaxAge      = defaultKeysMaxAge
	DefaultKeysMaxStale    = defaultKeysMaxStale
	DefaultRefetchInterval = defaultRefetchInterval
	MaxBodyBytes           = maxBodyBytes
)

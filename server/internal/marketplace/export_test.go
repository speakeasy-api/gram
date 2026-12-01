package marketplace

import "time"

// SetResolverClock replaces the clock that expires verified repositories.
func SetResolverClock(r *DBResolver, now func() time.Time) {
	r.now = now
}

// Package sessionlimits validates and converts the MCP session limits the
// management API sets on inbound session issuers (user_session_issuers) and
// outbound session clients (remote_session_clients): an
// inactivity timeout and a maximum duration, each stored as whole seconds in a
// nullable INTEGER column where NULL means no limit.
//
// On the API a limit is an optional integer. Omitted leaves the stored value
// unchanged, 0 removes the limit, and any other value must be at least
// MinimumSeconds.
package sessionlimits

import (
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// MinimumSeconds is the shortest limit the management API accepts. It matches
// the floor session enforcement applies (mcp.MinimumInactivityTimeout and the
// GREATEST(..., 3600) predicates in the inbound and outbound session expiry
// queries), so a stored value is
// always the one in force.
const MinimumSeconds = int(time.Hour / time.Second)

// MaximumSeconds is the largest value the INTEGER columns hold.
const MaximumSeconds = math.MaxInt32

// DefaultIssuerInactivitySeconds is the inactivity timeout new MCP sign-ins
// (inbound session issuers) get: 1 week.
const DefaultIssuerInactivitySeconds = 7 * 24 * 60 * 60

// DefaultIssuerMaximumHours is the maximum session length new MCP sign-ins get,
// alongside DefaultIssuerInactivitySeconds: 45 days.
const DefaultIssuerMaximumHours = 45 * 24

// Validate refuses a limit the API cannot store. nil (omitted) and 0 (no
// limit) are valid.
func Validate(field string, seconds *int) error {
	if seconds == nil || *seconds == 0 {
		return nil
	}
	switch {
	case *seconds < 0:
		return fmt.Errorf("%s must be positive, or 0 for no limit", field)
	case *seconds < MinimumSeconds:
		return fmt.Errorf("%s must be at least %d seconds (1 hour), or 0 for no limit", field, MinimumSeconds)
	case *seconds > MaximumSeconds:
		return fmt.Errorf("%s must not exceed %d seconds", field, MaximumSeconds)
	}
	return nil
}

// CreateParam is the column value a create writes: NULL for omitted or 0.
// Call Validate first.
func CreateParam(seconds *int) pgtype.Int4 {
	if seconds == nil || *seconds == 0 {
		return pgtype.Int4{Int32: 0, Valid: false}
	}
	return pgtype.Int4{Int32: int32(*seconds), Valid: true} //nolint:gosec // Validate bounds the value to int32.
}

// UpdateParam is the parameter an update query takes: NULL leaves the column
// unchanged, 0 clears it, and anything else sets it. Call Validate first.
func UpdateParam(seconds *int) pgtype.Int4 {
	if seconds == nil {
		return pgtype.Int4{Int32: 0, Valid: false}
	}
	return pgtype.Int4{Int32: int32(*seconds), Valid: true} //nolint:gosec // Validate bounds the value to int32.
}

// Changes reports whether an update to seconds would change the stored value.
func Changes(stored pgtype.Int4, seconds *int) bool {
	if seconds == nil {
		return false
	}
	if *seconds == 0 {
		return stored.Valid
	}
	return !stored.Valid || int(stored.Int32) != *seconds
}

// Set reports whether a create would store a limit.
func Set(seconds *int) bool {
	return seconds != nil && *seconds != 0
}

// View renders a stored limit for an API response: nil when there is none.
func View(stored pgtype.Int4) *int {
	if !stored.Valid {
		return nil
	}
	return new(int(stored.Int32))
}

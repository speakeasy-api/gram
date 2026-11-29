package dcr

// Mode is a user session issuer's dynamic client registration admission
// policy: whether its registration endpoint accepts new clients.
//
// It governs new registrations only. Clients registered before an issuer is
// set to ModeDisabled keep authenticating, refresh tokens included, because a
// registered client's identity is a client_id Speakeasy minted and an operator
// can see and revoke one by one. Turning registration off must not also end
// the sessions of every client the operator wants to keep. This is the
// opposite of CIMD admission, which the token endpoint also enforces.
type Mode string

const (
	// ModeEnabled accepts registrations from any client, subject only to
	// RFC 7591 request validation. It is the resolved default.
	ModeEnabled Mode = "enabled"

	// ModeDisabled refuses every registration with access_denied, and the
	// issuer omits registration_endpoint from its RFC 8414 metadata so that
	// clients do not discover a path they cannot use.
	ModeDisabled Mode = "disabled"
)

// ResolveMode maps a stored
// user_session_issuers.dynamic_client_registration_admission_mode value onto
// the effective policy. This is the ONLY place the resolution rules live.
//
// NULL resolves to ModeEnabled: registration was open on every issuer before
// this policy existed, and any other default would lock out every new client
// fleet-wide on deploy.
//
// A value outside the enum also resolves to ModeEnabled, failing OPEN. This
// deliberately inverts CIMD admission, which fails closed: there the failure
// mode is admitting an unwanted client, while here it is refusing every new
// client of the issuer because of one corrupt row, which is strictly worse.
// The returned bool reports whether the stored value was recognized; false
// means the caller must log the stored value.
//
// stored/valid mirror a nullable text column (pgtype.Text's String/Valid)
// without making this package depend on pgx for it.
func ResolveMode(stored string, valid bool) (Mode, bool) {
	if !valid {
		return ModeEnabled, true
	}
	switch mode := Mode(stored); mode {
	case ModeEnabled, ModeDisabled:
		return mode, true
	default:
		return ModeEnabled, false
	}
}

// IsValidMode reports whether a caller-supplied string is a writable mode.
// The management API validates input with it in application code, because the
// column carries no CHECK constraint.
func IsValidMode(value string) bool {
	switch Mode(value) {
	case ModeEnabled, ModeDisabled:
		return true
	default:
		return false
	}
}

// Modes returns every writable mode, for validation error messages and tool
// results that list the choices.
func Modes() []Mode {
	return []Mode{ModeEnabled, ModeDisabled}
}

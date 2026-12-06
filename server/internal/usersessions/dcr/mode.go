package dcr

// Mode is a dynamic client registration admission policy: whether an
// authorization server's registration endpoint accepts new clients.
//
// It governs new registrations only. Clients registered before registration
// is set to ModeDisabled keep authenticating, refresh tokens included,
// because a registered client's identity is a client_id Speakeasy minted and
// can revoke one by one. Turning registration off must not also end the
// sessions of every client that should keep working. This is the opposite of
// CIMD admission, which the token endpoint also enforces.
type Mode string

const (
	// ModeEnabled accepts registrations from any client, subject only to
	// RFC 7591 request validation.
	ModeEnabled Mode = "enabled"

	// ModeDisabled refuses every registration with access_denied, and the
	// authorization server omits registration_endpoint from its RFC 8414
	// metadata so that clients do not discover a path they cannot use.
	ModeDisabled Mode = "disabled"
)

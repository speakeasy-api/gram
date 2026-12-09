package remotesessions

// EndedReason is the closed set remote_sessions.ended_reason stores: why a
// grant stopped being renewable or was removed. A reason recorded since the
// grant's latest authorization wins over a later one; only a fresh
// authorization of a live row clears it.
//
// Two removals deliberately record nothing: a re-consent through another
// organization (a new grant replaces the old one in the same transaction),
// and clearing platform-key token copies after a move to customer-managed
// keys. A grant that passes a session limit with no admin edit of the limits
// also stays live with NULL columns; its state comes from the deadline columns.
type EndedReason string

const (
	// EndedReasonRenewalRefused: the provider answered a refresh with invalid_grant.
	EndedReasonRenewalRefused EndedReason = "renewal_refused"

	// EndedReasonRegistrationRejected: the provider answered a refresh with invalid_client.
	EndedReasonRegistrationRejected EndedReason = "registration_rejected"

	// EndedReasonDisconnected: the person disconnected their own connection.
	EndedReasonDisconnected EndedReason = "disconnected"

	// EndedReasonRevokedByAdmin: a project or organization admin revoked someone else's connection.
	EndedReasonRevokedByAdmin EndedReason = "revoked_by_admin"

	// EndedReasonRegistrationDeleted: the client registration the grant was minted through was deleted.
	EndedReasonRegistrationDeleted EndedReason = "registration_deleted"

	// EndedReasonRegistrationChanged: the registration's client ID was corrected or the client was re-registered.
	EndedReasonRegistrationChanged EndedReason = "registration_changed"

	// EndedReasonSessionLimitReached: an edit of the registration's session limits retired a grant they had
	// already expired; ended_at is when the limit expired it, not the edit.
	EndedReasonSessionLimitReached EndedReason = "session_limit_reached"

	// EndedReasonSignInEnded: a revoked Speakeasy sign-in retired the grant: the one it was made through,
	// or another whose live typed selection reached it. The grant's user_session_issuer_id does not say which.
	EndedReasonSignInEnded EndedReason = "sign_in_ended"

	// EndedReasonIssuerDeleted: the sign-in issuer the grant was made through was deleted.
	EndedReasonIssuerDeleted EndedReason = "issuer_deleted"
)

// stored is the query parameter for r; an empty reason stores NULL.
func (r EndedReason) stored() string { return string(r) }

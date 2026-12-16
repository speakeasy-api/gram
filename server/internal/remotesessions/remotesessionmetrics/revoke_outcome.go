package remotesessionmetrics

// RevokeOutcome labels the upstream-revoke metric series. Distinguishing
// "skipped" from "success" matters: an issuer advertising no revocation
// endpoint is the expected case for a large share of upstreams, and folding it
// into either success or failure would make the failure rate unreadable.
type RevokeOutcome string

const (
	RevokeOutcomeSuccess RevokeOutcome = "success"

	// RevokeOutcomeSkipped means Speakeasy had nothing to send: the issuer advertises
	// no revocation endpoint, or the session stored no token to revoke.
	RevokeOutcomeSkipped RevokeOutcome = "skipped"

	// RevokeOutcomeRejected means the upstream answered and refused. Per RFC 7009
	// §2.2 an unknown or already-revoked token is a 200, so a non-2xx is a real
	// rejection (bad client auth, unsupported token type, 503) rather than
	// "nothing to do". A 429 or 503 is retried; any other rejection is final.
	RevokeOutcomeRejected RevokeOutcome = "rejected"

	// RevokeOutcomeUnreachable means the request never produced an answer —
	// DNS, TLS, connection, or the revoke path's timeout. It is retried.
	RevokeOutcomeUnreachable RevokeOutcome = "unreachable"

	// RevokeOutcomeInternal means Speakeasy could not even build the request: an
	// unusable client auth configuration or endpoint, a client secret that does
	// not decrypt, or a database failure. Separated from the upstream-fault
	// outcomes because it is Speakeasy's to fix, not an upstream's behavior to
	// tolerate. Transient failures such as a database error are retried;
	// configuration that stays wrong is not.
	RevokeOutcomeInternal RevokeOutcome = "internal_error"

	// RevokeOutcomeKeyUnavailable means the organization's key could not open
	// the stored token or client secret right now, such as a suspended or
	// unreachable key. Its own series because, unlike an unreadable token, the
	// grant is still live upstream and a retry is scheduled.
	RevokeOutcomeKeyUnavailable RevokeOutcome = "key_unavailable"

	// RevokeOutcomeAbandoned means retrying a failed revocation was given up:
	// the grant expired upstream, its client or issuer changed after it was
	// removed, the subject connected again, or it was removed longer ago than
	// the retry window. Counted once when retrying ends, not as an attempt. Every retry
	// attempt records its own outcome too, so a provider that stays down adds
	// an unreachable or rejected per retry.
	RevokeOutcomeAbandoned RevokeOutcome = "abandoned"

	// RevokeOutcomeDropped means a bulk batch ran out of budget before the
	// session was attempted at all. Its own series so the batch total still adds
	// up and a rising share is legible as "batches are outgrowing the budget"
	// rather than hiding inside skipped. The session is retried.
	RevokeOutcomeDropped RevokeOutcome = "dropped"
)

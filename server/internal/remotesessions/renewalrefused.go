package remotesessions

import (
	"errors"

	"github.com/google/uuid"

	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// Reconnect is whether a subject must link a stored credential again, judged from stored state.
type Reconnect struct {
	// Needed: the subject has to reconnect.
	Needed bool

	// ClientID is the connection whose stored grant needs it, uuid.Nil when no one grant decided.
	ClientID uuid.UUID

	// RenewalRefused: that grant ended because its provider refused to renew it.
	RenewalRefused bool
}

// reconnectNeeded is a reconnect no one stored grant decided, or none.
func reconnectNeeded(needed bool) Reconnect {
	return Reconnect{Needed: needed, ClientID: uuid.Nil, RenewalRefused: false}
}

// grantReconnect is a reconnect sess's grant decided.
func grantReconnect(sess remotesessions_repo.RemoteSession) Reconnect {
	return Reconnect{Needed: true, ClientID: sess.RemoteSessionClientID, RenewalRefused: renewalRefused(sess)}
}

// renewalRefused reports that sess's grant ended, since its latest authorization, because its provider refused to renew it.
func renewalRefused(sess remotesessions_repo.RemoteSession) bool {
	if EndedReason(sess.EndedReason.String) != EndedReasonRenewalRefused || !sess.EndedAt.Valid {
		return false
	}
	authorized := sess.CreatedAt.Time
	if sess.AuthorizedAt.Valid {
		authorized = sess.AuthorizedAt.Time
	}
	return !sess.EndedAt.Time.Before(authorized)
}

// renewalRefusedError is ErrNoValidToken for a grant its provider refused to renew.
type renewalRefusedError struct{ clientID uuid.UUID }

func (e *renewalRefusedError) Error() string {
	return ErrNoValidToken.Error() + ": the provider refused to renew the grant"
}

func (e *renewalRefusedError) Unwrap() error { return ErrNoValidToken }

// noValidToken is ErrNoValidToken for the empty entry of clientID, naming a refused renewal.
func noValidToken(clientID uuid.UUID, entry UpstreamToken) error {
	if entry.renewalRefused {
		return &renewalRefusedError{clientID: clientID}
	}
	return ErrNoValidToken
}

// RenewalRefusedClient is the connection behind an ErrNoValidToken failure whose grant its provider refused to renew.
func RenewalRefusedClient(err error) (uuid.UUID, bool) {
	refused, ok := errors.AsType[*renewalRefusedError](err)
	if !ok || refused.clientID == uuid.Nil {
		return uuid.Nil, false
	}
	return refused.clientID, true
}

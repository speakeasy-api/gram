package remotesessions

import (
	"time"

	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
)

// ExpiryCause is the stored fact that keeps an expired grant from serving or renewing, as a short label.
type ExpiryCause string

const (
	ExpiryNone                 ExpiryCause = ""
	ExpirySignInUnreadable     ExpiryCause = "sign_in_unreadable"
	ExpiryAuthorizationEnded   ExpiryCause = "authorization_expired"
	ExpiryMaximumDuration      ExpiryCause = "maximum_duration"
	ExpiryInactivityLimit      ExpiryCause = "inactivity_limit"
	ExpiryRefreshExpired       ExpiryCause = "refresh_expired"
	ExpiryRegistrationRejected ExpiryCause = "registration_rejected"
	ExpiryNoRefreshToken       ExpiryCause = "no_refresh_token"
)

// expiryCauseOf names why an expired row can't be used. A cleared refresh token and one the
// provider never issued look the same, so both are no_refresh_token unless the registration was refused.
func expiryCauseOf(row remotesessions_repo.ListRemoteSessionStatusesForSubjectRow, unreadable bool, now time.Time) ExpiryCause {
	lapsed := func(t time.Time, valid bool) bool { return valid && !t.After(now) }
	switch {
	case unreadable:
		return ExpirySignInUnreadable
	case lapsed(row.AuthorizationExpiresAt.Time, row.AuthorizationExpiresAt.Valid):
		return ExpiryAuthorizationEnded
	case row.MaximumDurationReached:
		return ExpiryMaximumDuration
	case row.InactivityLimitReached:
		return ExpiryInactivityLimit
	case upstreamtokens.Has(upstreamtokens.Stored(row.RefreshTokenEncrypted, row.RefreshTokenOrgEncrypted)) && lapsed(row.RefreshExpiresAt.Time, row.RefreshExpiresAt.Valid):
		return ExpiryRefreshExpired
	case row.UpstreamRejectedAt.Valid:
		return ExpiryRegistrationRejected
	default:
		return ExpiryNoRefreshToken
	}
}

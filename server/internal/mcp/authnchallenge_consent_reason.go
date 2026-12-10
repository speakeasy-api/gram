package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

// reasonDate reads "14 Aug" in UTC, with the year when it is not the current
// one, joined by no-break spaces so a narrow card never splits it.
func reasonDate(now, at time.Time) string {
	at, now = at.UTC(), now.UTC()
	layout := "2 Jan"
	if at.Year() != now.Year() {
		layout = "2 Jan 2006"
	}
	return strings.ReplaceAll(at.Format(layout), " ", "\u00a0")
}

// reasonLimit names a session limit: whole hours as the duration presets do,
// whole minutes as minutes, and anything else exactly, to the second.
func reasonLimit(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return formatDurationHours(int(d / time.Hour))
	case d%time.Minute == 0:
		minutes := int(d / time.Minute)
		return fmt.Sprintf("%d %s", minutes, pluralize(minutes, "minute"))
	}
	parts := make([]string, 0, 3)
	for _, unit := range []struct {
		size time.Duration
		name string
	}{{time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		if n := int(d / unit.size); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, pluralize(n, unit.name)))
			d -= time.Duration(n) * unit.size
		}
	}
	return strings.Join(parts, " ")
}

// endedReason is a card with no live grant whose last one was removed. The
// cause is never shown: whoever removed it, the sentence stays true.
func endedReason(now time.Time, ended remotesessions.EndedConnection) string {
	return "Your last connection ended on " + reasonDate(now, ended.At) + "."
}

// expiredReason says why a stored grant can't be used: the first that applies
// of an unreadable sign-in, the grant's own recorded refusal and the earliest
// lapsed deadline, else a neutral sentence. A refusal recorded on the client
// rather than the grant is not this person's to read.
func expiredReason(now time.Time, service string, state remotesessions.RemoteSessionState) string {
	if state.SignInUnreadable {
		return "Speakeasy can no longer use your saved sign-in to " + service + "."
	}
	if state.EndedAt != nil {
		switch state.EndedReason {
		case remotesessions.EndedReasonRegistrationRejected:
			return service + " stopped accepting this connection on " + reasonDate(now, *state.EndedAt) + "."
		case remotesessions.EndedReasonRenewalRefused:
			return service + " stopped renewing this connection on " + reasonDate(now, *state.EndedAt) + "."
		case remotesessions.EndedReasonDisconnected, remotesessions.EndedReasonRevokedByAdmin, remotesessions.EndedReasonRegistrationDeleted,
			remotesessions.EndedReasonRegistrationChanged, remotesessions.EndedReasonSessionLimitReached, remotesessions.EndedReasonSignInEnded,
			remotesessions.EndedReasonIssuerDeleted:
			// A removal; a live grant reads from its deadlines.
		}
	}
	if reason := lapsedDeadlineReason(now, service, state); reason != "" {
		return reason
	}
	return "Its sign-in ended and can't be renewed."
}

// lapsedDeadlineReason names what stopped the grant first, empty when nothing
// has. Ties go to the authorization, then the maximum duration, the idle
// limit and running out of tokens. Tokens run out when the last of them
// lapses: the access token, and the refresh token's own deadline if it has one.
func lapsedDeadlineReason(now time.Time, service string, state remotesessions.RemoteSessionState) string {
	reason := ""
	var stoppedAt time.Time
	consider := func(at *time.Time, sentence func() string) {
		if at == nil || at.After(now) || (reason != "" && !at.Before(stoppedAt)) {
			return
		}
		reason, stoppedAt = sentence(), *at
	}
	consider(state.AuthorizationExpiresAt, func() string {
		return service + " set this connection to end on " + reasonDate(now, *state.AuthorizationExpiresAt) + "."
	})
	if state.MaxDuration > 0 {
		consider(state.MaxEndsAt, func() string {
			return "Connections to " + service + " last " + reasonLimit(state.MaxDuration) + ". Yours ended on " + reasonDate(now, *state.MaxEndsAt) + "."
		})
	}
	consider(state.IdleEndsAt, func() string {
		return "It wasn't used for " + reasonLimit(state.IdleLimit) + ", so it ended on " + reasonDate(now, *state.IdleEndsAt) + "."
	})
	if state.AccessExpiresAt != nil && !state.AccessExpiresAt.After(now) {
		switch {
		case !state.HasRefreshToken:
			consider(state.AccessExpiresAt, func() string {
				return "Its sign-in ended on " + reasonDate(now, *state.AccessExpiresAt) + " and can't be renewed."
			})
		case state.RefreshExpiresAt != nil && !state.RefreshExpiresAt.After(now):
			exhausted := *state.AccessExpiresAt
			if state.RefreshExpiresAt.After(exhausted) {
				exhausted = *state.RefreshExpiresAt
			}
			consider(&exhausted, func() string {
				return "This connection could be renewed until " + reasonDate(now, *state.RefreshExpiresAt) + "."
			})
		}
	}
	return reason
}

// unroutableReason says why a live grant doesn't reach this server. An empty
// recorded resource doesn't date the grant: hosted sign-ins omit it too.
func unroutableReason(service string) string {
	return "Your sign-in to " + service + " doesn't cover this server."
}

// consentEndedConnections loads, in one query, the last removed grant of each
// card with no live grant. Best effort: a failure logs and the cards say only
// "Not connected", which stays true.
func (s *Service) consentEndedConnections(ctx context.Context, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, clients []remotesessions.Client, statuses map[uuid.UUID]remotesessions.RemoteSessionState) map[uuid.UUID]remotesessions.EndedConnection {
	if challengeState.Subject == nil || challengeState.Subject.IsZero() {
		return nil
	}
	missing := make([]uuid.UUID, 0, len(clients))
	for _, c := range clients {
		if _, live := statuses[c.ID]; !live {
			missing = append(missing, c.ID)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	ended, err := s.remoteChallengeMgr.LatestEndedConnections(ctx, *challengeState.Subject, endpoint.ProjectID, endpoint.OrganizationID, endpoint.IsOrganizationGateway(), missing)
	if err != nil {
		s.logger.WarnContext(ctx, "load ended outbound sessions for consent cards", attr.SlogError(err))
		return nil
	}
	return ended
}

// NoCardCanConnect reports a page with cards none of whose Connect buttons
// can work, so nothing on it should ask the person to connect.
func (d consentTemplateData) NoCardCanConnect() bool {
	return len(d.RemoteSessionCards) > 0 && !slices.ContainsFunc(d.RemoteSessionCards, func(card remoteSessionCard) bool {
		return card.OffersConnect() && !card.ConnectBlock.Blocked()
	})
}

// ConnectHint is the line under a disabled Give access.
func (d consentTemplateData) ConnectHint() string {
	if d.NoCardCanConnect() {
		return "You can't give access yet."
	}
	return "Connect or reconnect a service above to give access."
}

// HasHistory reports a card that says what happened to an earlier connection:
// an expired or unroutable grant, or a removal it dates.
func (c remoteSessionCard) HasHistory() bool {
	return c.Expired || c.Unroutable || c.Reason != ""
}

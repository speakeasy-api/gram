package mcpmetrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/idjag"
)

// IDJAGExchangeOutcome is the closed set of ID-JAG redemption (jwt-bearer grant) outcomes.
type IDJAGExchangeOutcome string

const (
	// IDJAGExchangeAccepted: the exchange committed a session.
	IDJAGExchangeAccepted IDJAGExchangeOutcome = "accepted"
	// IDJAGExchangeRejected: the exchange was refused with a 4xx OAuth error.
	IDJAGExchangeRejected IDJAGExchangeOutcome = "rejected"
	// IDJAGExchangeError: the exchange failed with a server error.
	IDJAGExchangeError IDJAGExchangeOutcome = "error"
)

// IDJAGRejectionReason is the closed set of reasons [Metrics] records on
// oauth.id_jag.exchange under gram.oauth.id_jag.rejection_reason.
type IDJAGRejectionReason string

const (
	// IDJAGRejectionNone: the exchange was not rejected.
	IDJAGRejectionNone IDJAGRejectionReason = ""
	// IDJAGRejectionInvalidRequest: the token request was malformed.
	IDJAGRejectionInvalidRequest IDJAGRejectionReason = "invalid_request"
	// IDJAGRejectionClientNotCIMD: the client has no client ID metadata document, so it may not use the ID-JAG grant.
	IDJAGRejectionClientNotCIMD IDJAGRejectionReason = "client_not_cimd"
	// IDJAGRejectionClientNotAdmitted: the issuer's client ID metadata document admission refused the client.
	IDJAGRejectionClientNotAdmitted IDJAGRejectionReason = "client_not_admitted"
	// IDJAGRejectionClientBlocked: the organization blocked the client's AI tool.
	IDJAGRejectionClientBlocked IDJAGRejectionReason = "client_blocked"
	// IDJAGRejectionClientInvalid: the client is unknown, invalid, or failed authentication.
	IDJAGRejectionClientInvalid IDJAGRejectionReason = "client_invalid"
	// IDJAGRejectionClientMetadataUnavailable: the client's metadata document could not be fetched; recorded with the error outcome.
	IDJAGRejectionClientMetadataUnavailable IDJAGRejectionReason = "client_metadata_unavailable"
	// IDJAGRejectionClientRateLimited: the caller's address may not start
	// another fetch of an unknown client's metadata document yet; no fetch ran.
	IDJAGRejectionClientRateLimited IDJAGRejectionReason = "client_rate_limited"
	// IDJAGRejectionClientCheckUnavailable: whether the client is blocked could not be determined; recorded with the error outcome.
	IDJAGRejectionClientCheckUnavailable IDJAGRejectionReason = "client_check_unavailable"
	// IDJAGRejectionResourceMismatch: a resource indicator named another server.
	IDJAGRejectionResourceMismatch IDJAGRejectionReason = "resource_mismatch"
	// IDJAGRejectionSubjectNotAuthorized: the resolved user lacks access.
	IDJAGRejectionSubjectNotAuthorized IDJAGRejectionReason = "subject_not_authorized"
	// IDJAGRejectionResourceNotAvailable: the assertion named no resource and
	// the resolved user lacks access to the server the request chose.
	IDJAGRejectionResourceNotAvailable IDJAGRejectionReason = "resource_not_available"
	// IDJAGRejectionUpstreamCredentialChoice: the requested outbound
	// credential choice was refused.
	IDJAGRejectionUpstreamCredentialChoice IDJAGRejectionReason = "upstream_credential_choice" //nolint:gosec // a metric reason, not a credential
	// IDJAGRejectionAssertionOther: the validator refused the assertion for
	// a reason this set does not name yet.
	IDJAGRejectionAssertionOther IDJAGRejectionReason = "assertion_other"
)

// idJAGValidatorReasons are the validator reasons recorded as themselves.
var idJAGValidatorReasons = map[idjag.Reason]struct{}{
	idjag.ReasonMalformed:              {},
	idjag.ReasonTypeMismatch:           {},
	idjag.ReasonTrustUnavailable:       {},
	idjag.ReasonIssuerMismatch:         {},
	idjag.ReasonKeyUnknown:             {},
	idjag.ReasonKeyUnresolvable:        {},
	idjag.ReasonKeyStoreUnavailable:    {},
	idjag.ReasonKeyResolverFault:       {},
	idjag.ReasonKeyUnusable:            {},
	idjag.ReasonKeyBudgetExhausted:     {},
	idjag.ReasonSignatureInvalid:       {},
	idjag.ReasonClaimsMalformed:        {},
	idjag.ReasonAudienceMismatch:       {},
	idjag.ReasonResourceMismatch:       {},
	idjag.ReasonResourceNotIndicated:   {},
	idjag.ReasonClientMismatch:         {},
	idjag.ReasonSubjectMissing:         {},
	idjag.ReasonEmailMissing:           {},
	idjag.ReasonExpiryMissing:          {},
	idjag.ReasonIssuedAtMissing:        {},
	idjag.ReasonExpired:                {},
	idjag.ReasonNotYetValid:            {},
	idjag.ReasonLifetimeTooLong:        {},
	idjag.ReasonIDMissing:              {},
	idjag.ReasonNotProvisioned:         {},
	idjag.ReasonSubjectUnavailable:     {},
	idjag.ReasonReplayed:               {},
	idjag.ReasonReplayStoreUnavailable: {},
	idjag.ReasonVerifierMisconfigured:  {},
}

// IDJAGRejectionFromValidator maps a validator reason into the closed set.
// A reason added to the validator later records as assertion_other until it
// is listed here.
func IDJAGRejectionFromValidator(reason idjag.Reason) IDJAGRejectionReason {
	if _, ok := idJAGValidatorReasons[reason]; ok {
		return IDJAGRejectionReason(reason)
	}
	return IDJAGRejectionAssertionOther
}

// RecordIDJAGReleaseFailed counts an assertion a failed exchange could not give back.
func (m *Metrics) RecordIDJAGReleaseFailed(ctx context.Context, issuerID string) {
	if m == nil || m.oauthIDJAGReleaseFailedCounter == nil {
		return
	}
	m.oauthIDJAGReleaseFailedCounter.Add(ctx, 1, metric.WithAttributes(attr.UserSessionIssuerID(issuerID)))
}

// RecordIDJAGExchange records one ID-JAG jwt-bearer redemption. reason is set for a
// rejection, and for a failure whose cause is bounded, including a validator
// refusal recorded as an error. The client ID is deliberately not a
// dimension: it may be a client metadata document URL chosen by the caller.
func (m *Metrics) RecordIDJAGExchange(ctx context.Context, issuerID string, outcome IDJAGExchangeOutcome, reason IDJAGRejectionReason) {
	if m == nil || m.oauthIDJAGExchangeCounter == nil {
		return
	}
	kv := []attribute.KeyValue{
		attr.UserSessionIssuerID(issuerID),
		attr.OAuthIDJAGOutcome(string(outcome)),
	}
	if reason != IDJAGRejectionNone {
		kv = append(kv, attr.OAuthIDJAGRejectionReason(reason))
	}
	m.oauthIDJAGExchangeCounter.Add(ctx, 1, metric.WithAttributes(kv...))
}

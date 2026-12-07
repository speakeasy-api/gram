package dcr

import (
	"github.com/speakeasy-api/gram/server/internal/oautherr"
)

// Outcome is how one registration request ended. Every request that reaches
// a registration handler records exactly one.
type Outcome string

const (
	// OutcomeRegistered: a client was created and its registration response
	// written.
	OutcomeRegistered Outcome = "registered"

	// OutcomeInvalid: the request parsed but its client metadata was refused
	// (RFC 7591 §3.2.2).
	OutcomeInvalid Outcome = "invalid"

	// OutcomeMalformed: the request could not be read as client metadata at
	// all: a wrong Content-Type, an oversized body, or a body that is not
	// JSON.
	OutcomeMalformed Outcome = "malformed"

	// OutcomeError: the request failed on Speakeasy's side, or the caller
	// went away before it finished.
	OutcomeError Outcome = "error"

	// OutcomeDeniedDisabled: the authorization server's admission policy
	// does not accept dynamic client registration.
	OutcomeDeniedDisabled Outcome = "denied_disabled"

	// OutcomeDeniedRedirectHost: a redirect URI names a host outside the
	// issuer's allowed redirect hosts.
	OutcomeDeniedRedirectHost Outcome = "denied_redirect_host"

	// OutcomeRateLimited: the caller's address registered too many clients
	// recently and was refused before its request was read. It carries no
	// reason.
	OutcomeRateLimited Outcome = "rate_limited"
)

// Reason is the bounded detail behind an outcome other than OutcomeRegistered
// and OutcomeRateLimited.
type Reason string

const (
	// ReasonNone is the reason recorded with OutcomeRegistered and
	// OutcomeRateLimited.
	ReasonNone Reason = ""

	// ReasonContentType: the Content-Type was not application/json.
	ReasonContentType Reason = "content_type"

	// ReasonBodyTooLarge: the body exceeded the registration size limit.
	ReasonBodyTooLarge Reason = "body_too_large"

	// ReasonInvalidJSON: the body was not a JSON client metadata document.
	ReasonInvalidJSON Reason = "invalid_json"

	// ReasonInvalidClientMetadata is the RFC 7591 invalid_client_metadata
	// error.
	ReasonInvalidClientMetadata Reason = oautherr.CodeInvalidClientMetadata

	// ReasonInvalidRedirectURI is the RFC 7591 invalid_redirect_uri error.
	ReasonInvalidRedirectURI Reason = oautherr.CodeInvalidRedirectURI

	// ReasonInvalidOther is any other error code an invalid request was
	// refused with. Folding unknown codes here keeps the dimension bounded if
	// validation ever grows a new one.
	ReasonInvalidOther Reason = "other"

	// ReasonDisabled: the admission policy refused the registration.
	ReasonDisabled Reason = "disabled"

	// ReasonRedirectHost: the issuer's redirect host policy refused the
	// registration.
	ReasonRedirectHost Reason = "redirect_host"

	// ReasonInternal: Speakeasy failed to complete the registration.
	ReasonInternal Reason = "internal"

	// ReasonCanceled: the caller went away before the registration finished.
	ReasonCanceled Reason = "canceled"
)

// InvalidReason maps the RFC 7591 error code an invalid request was refused
// with onto the bounded Reason set.
func InvalidReason(code string) Reason {
	switch code {
	case oautherr.CodeInvalidClientMetadata:
		return ReasonInvalidClientMetadata
	case oautherr.CodeInvalidRedirectURI:
		return ReasonInvalidRedirectURI
	default:
		return ReasonInvalidOther
	}
}

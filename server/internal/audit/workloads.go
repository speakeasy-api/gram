package audit

import (
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// ActionWorkloadSignIn records an admitted workload exchanging its
	// issuer's identity token for Speakeasy credentials. It is machine access,
	// so the securityevent package records it in the security log.
	ActionWorkloadSignIn Action = "workload:sign_in"
)

// WorkloadSignInMetadata says which trust decision let a workload sign in.
type WorkloadSignInMetadata struct {
	// Issuer is the external issuer URL the identity token named.
	Issuer string `json:"issuer"`

	// WorkloadIssuerID is the trusted workload issuer that vouched for the
	// token.
	WorkloadIssuerID string `json:"workload_issuer_id"`

	// Subject is the token's subject, which an admission rule admitted.
	Subject string `json:"subject"`
}

// LogWorkloadSignInEvent is an admitted workload signing in. The actor is the
// agent the workload acts for, so the entry is attributed to that agent; the
// subject is the workload itself.
type LogWorkloadSignInEvent struct {
	OrganizationID string

	// ProjectID is the project whose MCP server the workload signed in to,
	// or invalid for an organization-wide sign-in.
	ProjectID uuid.NullUUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	// WorkloadURN names the workload by its issuer and subject.
	WorkloadURN urn.Principal

	Metadata WorkloadSignInMetadata
}

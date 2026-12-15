package k8s

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

var _ CustomDomainProvisioner = (*StubProvisioner)(nil)
var _ CustomDomainProvisioner = (*IngressProvisioner)(nil)

// ErrResourceOwnershipConflict indicates an existing Kubernetes resource
// belongs to a different custom domain row or is unmanaged.
var ErrResourceOwnershipConflict = errors.New("kubernetes resource belongs to another custom domain")

// ErrClaimNotLiveOwner reports that the claim driving an Apply is not the live
// verified owner of its hostname, so the Apply stops before writing further
// Kubernetes resources.
var ErrClaimNotLiveOwner = errors.New("custom domain claim is not the live verified owner of the hostname")

// ErrPrimaryIngressMissing reports that the primary ingress is absent when an
// Apply is about to write an auxiliary ingress, for example because a
// concurrent cleanup removed it. The condition is transient: the caller keeps
// its stored resource names and retries.
var ErrPrimaryIngressMissing = errors.New("primary ingress missing before auxiliary write")

type ProvisionerKind string

const ProvisionerKindIngress ProvisionerKind = "ingress"

// Orphan reconciliation and ownership checks rely on every provisioner
// applying these labels and annotations.
const (
	managedByLabelKey             = "app.kubernetes.io/managed-by"
	managedByLabelValue           = "custom-domain-chart"
	customDomainLabelKey          = "custom-domain"
	customDomainRoleKey           = "custom-domain-role"
	customDomainRoleMain          = "primary"
	customDomainRoleRoot          = "root"
	customDomainRoleWellKnownRoot = "wellknown-root"

	// Annotations store full ownership identity without the 63-character
	// Kubernetes label value limit.
	customDomainAnnotationKey   = "speakeasy.com/custom-domain"
	customDomainIDAnnotationKey = "speakeasy.com/custom-domain-id"
)

// RouteConfig is the desired routing state for one custom domain.
type RouteConfig struct {
	// CustomDomainID identifies the owning custom_domains row. When non-nil,
	// it is stamped on Kubernetes annotations and checked before updates or
	// deletes.
	CustomDomainID uuid.UUID

	// PredecessorIDs lists tombstoned custom_domains rows for the same
	// hostname. Apply may take over or remove resources annotated with one of
	// these IDs, so a verified replacement owner inherits the hostname's
	// resources. Resources annotated with any other ID are a conflict.
	PredecessorIDs []uuid.UUID

	// Domain is the custom domain hostname.
	Domain string

	// ResourceName preserves an existing primary resource name across
	// reconciles. Empty derives a new name from Domain.
	ResourceName string

	// SecretName preserves an existing TLS Secret name across reconciles.
	// Empty derives a new name from ResourceName or Domain.
	SecretName string

	// IPAllowlist restricts inbound traffic to the given IPv4 addresses or
	// CIDRs. Empty removes the restriction.
	IPAllowlist []string

	// RootTarget rewrites root requests and root OAuth discovery paths to the
	// given MCP path when non-nil; nil removes the secondary ingresses.
	RootTarget *string

	// VerifyOwner reports whether CustomDomainID is the live verified owner of
	// Domain in the system of record. Apply calls it before each ingress
	// create, update, or delete, and writes nothing more when it returns an
	// error. Callers
	// return an error wrapping ErrClaimNotLiveOwner when the claim is deleted,
	// unverified, or replaced. A nil VerifyOwner skips the check.
	VerifyOwner func(ctx context.Context) error
}

// ResourceOwner identifies the custom domain row that owns a Kubernetes
// resource being updated or deleted.
type ResourceOwner struct {
	// CustomDomainID identifies the owning custom_domains row when known.
	CustomDomainID uuid.UUID

	// Domain is the canonical hostname of the owning custom domain.
	Domain string

	// predecessorIDs are tombstoned rows whose resources an authoritative
	// Apply may adopt. Delete never sets it, so cleanup only removes resources
	// annotated with CustomDomainID.
	predecessorIDs []uuid.UUID
}

// SetupResult carries the provisioned primary resource identifiers.
// SecretName is empty when the provisioner does not own a TLS Secret.
type SetupResult struct {
	// ResourceName is the primary Kubernetes resource name (for example, an Ingress).
	ResourceName string

	// SecretName is the TLS Secret name referenced by the provisioned resource.
	// cert-manager writes the Secret and names the Certificate after it; the
	// provisioner never reads or writes the Secret itself.
	SecretName string
}

// CustomDomainProvisioner abstracts Kubernetes custom-domain provisioning.
// Get probes resource existence only; readiness polling is a follow-up.
// Delete is idempotent. It verifies ownership, removes the routing resources
// and leaves the TLS Secret to garbage collection through its Certificate; secretName is used
// only for the log line.
//
// DeleteUnrecordedBinding removes the hostname-derived primary, root and
// well-known root ingresses of a deleted custom domain row only when each
// carries exactly owner's custom domain ID, and leaves every other object in
// place. It never runs the legacy-name sweep. It serves rows that store no
// resource names, and derived bindings whose full delete would reach a live
// owner's legacy ingress.
//
// Apply accepts the complete desired route state. It is idempotent: a non-empty
// allowlist restricts inbound traffic, an empty list removes the restriction,
// and RootTarget controls whether the custom-domain root route exists.
type CustomDomainProvisioner interface {
	Kind() ProvisionerKind
	Apply(ctx context.Context, config RouteConfig) (SetupResult, error)
	Get(ctx context.Context, resourceName string) error
	Delete(ctx context.Context, resourceName, secretName string, owner ResourceOwner) error
	DeleteUnrecordedBinding(ctx context.Context, owner ResourceOwner) error
}

// LegacyBindingCandidate is a live verified custom domain whose Kubernetes
// resources may still include legacy unhashed-name Ingresses.
type LegacyBindingCandidate struct {
	// CustomDomainID identifies the custom_domains row.
	CustomDomainID uuid.UUID

	// Domain is the custom domain hostname.
	Domain string

	// ResourceName is the stored primary resource name, or empty when the row
	// has none.
	ResourceName string

	// PredecessorIDs lists tombstoned rows for the same hostname, as passed to
	// Apply in RouteConfig.PredecessorIDs.
	PredecessorIDs []uuid.UUID
}

// LegacyResourceFinder is implemented by provisioners that can report which
// custom domains still have legacy unhashed-name resources that a reconcile
// would remove.
type LegacyResourceFinder interface {
	FindLegacyResourceOwners(ctx context.Context, bindings []LegacyBindingCandidate) ([]uuid.UUID, error)
}

var _ LegacyResourceFinder = (*IngressProvisioner)(nil)

// ProvisionerFactory creates a CustomDomainProvisioner for the given kind.
// *KubernetesClients implements this interface; tests can inject a stub.
type ProvisionerFactory interface {
	Provisioner(kind ProvisionerKind) CustomDomainProvisioner
}

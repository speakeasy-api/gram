package k8s

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/attr"
)

// StubProvisioner is a no-op CustomDomainProvisioner for local environments
// where Kubernetes is unavailable. It records calls so tests can assert behaviour.
type StubProvisioner struct {
	kind   ProvisionerKind
	logger *slog.Logger
	calls  []StubCall
}

// NewStubProvisioner creates a StubProvisioner for use in tests.
func NewStubProvisioner(kind ProvisionerKind, logger *slog.Logger) *StubProvisioner {
	return &StubProvisioner{kind: kind, logger: logger, calls: nil}
}

// StubCall records a single invocation of a StubProvisioner method.
type StubCall struct {
	// Method is the provisioner method name ("Apply", "Get", "Delete", or
	// "DeleteUnrecordedBinding").
	Method string

	// CustomDomainID is the owning custom domain row ID when provided.
	CustomDomainID uuid.UUID

	// Domain is the hostname associated with the call.
	Domain string

	// ResourceName is the primary resource name passed to or derived by the call.
	ResourceName string

	// SecretName is the TLS Secret name passed to the call.
	SecretName string

	// IPAllowlist is the allowlist passed to Apply.
	IPAllowlist []string

	// RootTarget is the root rewrite target passed to Apply.
	RootTarget *string
}

func (p *StubProvisioner) Kind() ProvisionerKind { return p.kind }

func (p *StubProvisioner) Apply(ctx context.Context, config RouteConfig) (SetupResult, error) {
	p.calls = append(p.calls, StubCall{
		Method:         "Apply",
		CustomDomainID: config.CustomDomainID,
		Domain:         config.Domain,
		ResourceName:   config.ResourceName,
		SecretName:     config.SecretName,
		IPAllowlist:    config.IPAllowlist,
		RootTarget:     config.RootTarget,
	})
	p.logger.InfoContext(ctx, "stub provisioner: apply (no-op)", attr.SlogURLDomain(config.Domain))
	name := config.ResourceName
	if name == "" {
		name, _ = SanitizeDomainForK8sName(config.Domain)
	}
	return SetupResult{ResourceName: name, SecretName: config.SecretName}, nil
}

func (p *StubProvisioner) Get(ctx context.Context, resourceName string) error {
	p.calls = append(p.calls, StubCall{
		Method:         "Get",
		CustomDomainID: uuid.Nil,
		Domain:         "",
		ResourceName:   resourceName,
		SecretName:     "",
		IPAllowlist:    nil,
		RootTarget:     nil,
	})
	p.logger.InfoContext(ctx, "stub provisioner: get (no-op)", attr.SlogResourceName(resourceName))
	return nil
}

func (p *StubProvisioner) Delete(ctx context.Context, resourceName, secretName string, owner ResourceOwner) error {
	p.calls = append(p.calls, StubCall{
		Method:         "Delete",
		CustomDomainID: owner.CustomDomainID,
		Domain:         owner.Domain,
		ResourceName:   resourceName,
		SecretName:     secretName,
		IPAllowlist:    nil,
		RootTarget:     nil,
	})
	p.logger.InfoContext(ctx, "stub provisioner: delete (no-op)", attr.SlogResourceName(resourceName))
	return nil
}

func (p *StubProvisioner) DeleteUnrecordedBinding(ctx context.Context, owner ResourceOwner) error {
	p.calls = append(p.calls, StubCall{
		Method:         "DeleteUnrecordedBinding",
		CustomDomainID: owner.CustomDomainID,
		Domain:         owner.Domain,
		ResourceName:   "",
		SecretName:     "",
		IPAllowlist:    nil,
		RootTarget:     nil,
	})
	p.logger.InfoContext(ctx, "stub provisioner: delete unrecorded binding (no-op)", attr.SlogURLDomain(owner.Domain))
	return nil
}

// Calls returns all recorded invocations. Intended for test assertions.
func (p *StubProvisioner) Calls() []StubCall { return p.calls }

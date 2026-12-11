package usersessions

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const (
	// NewOrganizationIssuerSlug names the issuer a new organization starts with.
	NewOrganizationIssuerSlug = "default"

	// newOrganizationIssuerAuthnChallengeMode is how that issuer signs people
	// in. Interactive is the mode every new issuer uses.
	newOrganizationIssuerAuthnChallengeMode = "interactive"
)

// NewOrganizationIssuerProvisioner binds ProvisionNewOrganizationIssuerTx to
// auditLogger and hosts, for a creator of organizations that cannot import
// this package.
func NewOrganizationIssuerProvisioner(auditLogger *audit.Logger, hosts authserver.Hosts) func(ctx context.Context, tx pgx.Tx, organizationID string, actor urn.Principal, actorDisplayName *string) error {
	return func(ctx context.Context, tx pgx.Tx, organizationID string, actor urn.Principal, actorDisplayName *string) error {
		return ProvisionNewOrganizationIssuerTx(ctx, tx, auditLogger, hosts, organizationID, actor, actorDisplayName)
	}
}

// ProvisionNewOrganizationIssuerTx creates the organization-level user session
// issuer for an organization created in tx, and records its creation in the
// audit log. The issuer is a shared authorization server on the server URL,
// not the authentication host, with its issuer URL unpinned; admins move a
// sign-in to the authentication host where a client needs it. Call
// it after the organization's default entitlements are seeded, and only from
// a transaction that creates the organization: it never runs against an
// organization that already exists.
//
// It creates nothing when the organization already has a live
// organization-level issuer, so signup and the identity
// provider's mirror of the same organization end with exactly one.
func ProvisionNewOrganizationIssuerTx(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, hosts authserver.Hosts, organizationID string, actor urn.Principal, actorDisplayName *string) error {
	_, err := provisionOrganizationIssuerTx(ctx, tx, auditLogger, hosts, organizationID, actor, actorDisplayName)
	return err
}

// ProvisionOrganizationIssuer runs the same provisioning for an organization
// that already exists, in its own transaction, and reports whether it created
// an issuer. It creates nothing, and reports false, for an organization that
// already has a live organization-level issuer, so running it again is safe.
func ProvisionOrganizationIssuer(ctx context.Context, db *pgxpool.Pool, auditLogger *audit.Logger, hosts authserver.Hosts, organizationID string, actor urn.Principal, actorDisplayName *string) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	created, err := provisionOrganizationIssuerTx(ctx, tx, auditLogger, hosts, organizationID, actor, actorDisplayName)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit organization user session issuer: %w", err)
	}
	return created, nil
}

func provisionOrganizationIssuerTx(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, hosts authserver.Hosts, organizationID string, actor urn.Principal, actorDisplayName *string) (bool, error) {
	// Serializes two creators of the same organization, such as signup and the
	// identity provider's mirror, so the second sees the first one's issuer.
	reconcileScope, err := upstreamclients.LockOrganizationScope(ctx, tx, organizationID)
	if err != nil {
		return false, fmt.Errorf("lock organization client writer scope: %w", err)
	}

	existing, err := upstreamclientsrepo.New(tx).ListOrganizationLevelUserSessionIssuerIDs(ctx, organizationID)
	if err != nil {
		return false, fmt.Errorf("list organization-level user session issuers: %w", err)
	}
	if len(existing) > 0 {
		return false, nil
	}

	sessionDuration := time.Duration(sessionlimits.DefaultIssuerMaximumHours) * time.Hour
	row, err := repo.New(tx).CreateOrganizationUserSessionIssuer(ctx, repo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID:                  conv.ToPGText(organizationID),
		Slug:                            NewOrganizationIssuerSlug,
		AuthnChallengeMode:              newOrganizationIssuerAuthnChallengeMode,
		SessionDuration:                 pgtype.Interval{Microseconds: sessionDuration.Microseconds(), Days: 0, Months: 0, Valid: true},
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: sessionlimits.DefaultIssuerInactivitySeconds, Valid: true},
		AllowedRedirectHosts:            nil,
		TrustedRemoteSessionIssuerID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TrustedRemoteSessionClientID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		AuthorizationServerMode:         conv.ToPGText(string(authserver.ModeShared)),
		UseAuthenticationHost:           pgtype.Bool{Bool: false, Valid: true},
	})
	if err != nil {
		return false, fmt.Errorf("create organization user session issuer: %w", err)
	}
	if _, err := hosts.SharedAuthorizationServer(row); err != nil {
		return false, fmt.Errorf("check shared authorization server: %w", err)
	}

	if err := auditLogger.LogUserSessionIssuerCreate(ctx, tx, audit.LogUserSessionIssuerCreateEvent{
		OrganizationID:                 organizationID,
		ProjectID:                      uuid.Nil,
		Actor:                          actor,
		ActorDisplayName:               actorDisplayName,
		ActorSlug:                      nil,
		UserSessionIssuerURN:           urn.NewUserSessionIssuer(row.ID),
		Slug:                           row.Slug,
		UserSessionIssuerSnapshotAfter: UserSessionIssuerView(row),
	}); err != nil {
		return false, fmt.Errorf("audit organization user session issuer creation: %w", err)
	}

	// Whether the organization has one organization-level issuer decides
	// whether its gateway fronts every server. A new organization has no
	// servers yet, but reconciling keeps that true if it ever does.
	if err := upstreamclients.ReconcileOrganizationInLockedTransaction(ctx, tx, organizationID, reconcileScope); err != nil {
		return false, fmt.Errorf("reconcile organization clients: %w", err)
	}

	return true, nil
}

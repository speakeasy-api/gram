// Package serverissuer mints the user_session_issuer an MCP server carries for
// its lifetime. It depends only on the issuer table, so any package that
// creates servers can use it.
package serverissuer

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const (
	mintedIssuerSessionDuration      = sessionlimits.DefaultIssuerMaximumHours * time.Hour
	userSessionResourceSlugMaxLen    = 40
	userSessionResourceSlugSuffixLen = 8
)

// Match buildUserSessionResourceSlug in the dashboard so server- and
// client-created issuers use the same slug format.
func buildUserSessionResourceSlug(baseSlug string) (string, error) {
	suffix, err := conv.GenerateRandomSlug(userSessionResourceSlugSuffixLen)
	if err != nil {
		return "", fmt.Errorf("generate user session resource slug suffix: %w", err)
	}

	normalizedBase := conv.ToSlug(baseSlug)
	if normalizedBase == "" {
		normalizedBase = "mcp"
	}

	maxBaseLen := userSessionResourceSlugMaxLen - len(suffix) - 1
	if len(normalizedBase) > maxBaseLen {
		normalizedBase = normalizedBase[:maxBaseLen]
	}
	normalizedBase = strings.TrimRight(normalizedBase, "-")
	if normalizedBase == "" {
		normalizedBase = "mcp"
	}

	return normalizedBase + "-" + suffix, nil
}

// Mint creates the user_session_issuer a remote-, tunneled- or first-party
// backed server carries for its lifetime, inside the caller's create
// transaction so a failed create can never leak an orphan issuer. The issuer
// is slugged after the given resource, so it reads naturally in the issuer
// list and stays unique per resource. Meta MCP creation mints its gateway
// issuer through this too.
func Mint(
	ctx context.Context,
	dbtx pgx.Tx,
	organizationID string,
	projectID uuid.UUID,
	serverSlug string,
) (uuid.NullUUID, error) {
	issuerSlug, err := buildUserSessionResourceSlug(serverSlug)
	if err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, err
	}

	issuer, err := usersessionsrepo.New(dbtx).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		AllowedRedirectHosts:    nil,
		AuthorizationServerMode: pgtype.Text{String: "", Valid: false},
		UseAuthenticationHost:   pgtype.Bool{Bool: false, Valid: false},
		ProjectID:               projectID,
		OrganizationID:          conv.ToPGText(organizationID),
		Slug:                    issuerSlug,
		AuthnChallengeMode:      "interactive",
		SessionDuration: pgtype.Interval{
			Microseconds: mintedIssuerSessionDuration.Microseconds(),
			Days:         0,
			Months:       0,
			Valid:        true,
		},
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: sessionlimits.DefaultIssuerInactivitySeconds, Valid: true},
	})
	if err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, fmt.Errorf("create inbound session issuer: %w", err)
	}
	return uuid.NullUUID{UUID: issuer.ID, Valid: true}, nil
}

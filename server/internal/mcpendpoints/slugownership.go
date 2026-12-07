package mcpendpoints

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

var (
	// ErrInvalidSlugPrefix reports that a platform-domain slug does not begin
	// with the caller's organization slug followed by a hyphen and a non-empty suffix.
	ErrInvalidSlugPrefix = errors.New("mcp endpoint slug does not start with the organization slug prefix")

	// ErrSlugOwnedByAnotherOrganization reports that a platform-domain slug
	// resolves to another organization by longest matching slug prefix or exact slug match.
	ErrSlugOwnedByAnotherOrganization = errors.New("mcp endpoint slug belongs to another organization")
)

// IsSlugOwnershipError reports whether err is a client-side slug ownership
// refusal rather than an unexpected infrastructure error.
func IsSlugOwnershipError(err error) bool {
	return errors.Is(err, ErrInvalidSlugPrefix) || errors.Is(err, ErrSlugOwnedByAnotherOrganization)
}

// ValidateSlugOwnership checks that the calling organization owns a
// platform-domain MCP endpoint slug. Custom-domain slugs are isolated to their
// domain and pass without a prefix check.
//
// On the platform domain, the slug must start with organizationSlug followed by
// a hyphen and at least one character, and the organization in
// organization_metadata with the longest matching slug (among organizationSlug,
// any longer hyphen-bounded prefix of slug, and slug itself) must be the caller.
func ValidateSlugOwnership(
	ctx context.Context,
	db repo.DBTX,
	slug string,
	customDomainID uuid.NullUUID,
	organizationID string,
	organizationSlug string,
) error {
	if customDomainID.Valid {
		return nil
	}

	if organizationID == "" || !hasOrganizationSlugPrefix(slug, organizationSlug) {
		return fmt.Errorf("%w: mcp endpoint slug must be prefixed with the organization slug %q", ErrInvalidSlugPrefix, organizationSlug)
	}

	candidates := slugOwnerCandidates(slug, organizationSlug)

	owner, err := orgrepo.New(db).GetLongestOrganizationBySlugIn(ctx, candidates)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: organization slug %q not found", ErrInvalidSlugPrefix, organizationSlug)
	case err != nil:
		return fmt.Errorf("resolve mcp endpoint slug owner: %w", err)
	case owner.ID == organizationID && owner.Slug == organizationSlug:
		return nil
	default:
		return fmt.Errorf("%w: mcp endpoint slug is outside the organization slug %q namespace", ErrSlugOwnedByAnotherOrganization, organizationSlug)
	}
}

// hasOrganizationSlugPrefix reports whether slug begins with organizationSlug
// followed by a hyphen and at least one character.
func hasOrganizationSlugPrefix(slug, organizationSlug string) bool {
	if organizationSlug == "" {
		return false
	}
	prefix := organizationSlug + "-"
	return strings.HasPrefix(slug, prefix) && len(slug) > len(prefix)
}

// slugOwnerCandidates returns organizationSlug, every strictly longer
// hyphen-bounded prefix of slug, and slug itself.
func slugOwnerCandidates(slug, organizationSlug string) []string {
	candidates := []string{organizationSlug}
	for i := len(organizationSlug) + 1; i < len(slug); i++ {
		if slug[i] == '-' {
			candidates = append(candidates, slug[:i])
		}
	}
	candidates = append(candidates, slug)
	return candidates
}

func slugOwnershipOopsError(ctx context.Context, logger *slog.Logger, err error) error {
	if IsSlugOwnershipError(err) {
		return oops.E(oops.CodeInvalid, err, "invalid slug").LogWarn(ctx, logger)
	}
	return oops.E(oops.CodeUnexpected, err, "validate mcp endpoint slug ownership").LogError(ctx, logger)
}

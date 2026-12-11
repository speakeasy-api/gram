package admin

import (
	"context"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
)

// defaultIssuerBatchSize is how many organizations one
// createDefaultUserSessionIssuers request works through. Each takes its own
// transaction and organization lock, so 100 keeps a request to a few seconds;
// the page calls it again until the cursor runs out.
const defaultIssuerBatchSize = 100

// requireDefaultIssuerCreation refuses the bulk create outside the deployment
// Consolidation Station runs in.
func (s *Service) requireDefaultIssuerCreation() error {
	if s.organizationIssuersUnavailable != nil {
		return oops.E(oops.CodeUnavailable, s.organizationIssuersUnavailable, "%v", s.organizationIssuersUnavailable)
	}
	return nil
}

func (s *Service) CountOrganizationsWithoutUserSessionIssuer(ctx context.Context, _ *gen.CountOrganizationsWithoutUserSessionIssuerPayload) (*gen.CountOrganizationsWithoutUserSessionIssuerResult, error) {
	if err := s.requireDefaultIssuerCreation(); err != nil {
		return nil, err
	}

	count, err := repo.New(s.db).CountOrganizationsWithoutOrganizationUserSessionIssuer(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count organizations without an organization MCP sign-in").LogError(ctx, s.logger)
	}
	return &gen.CountOrganizationsWithoutUserSessionIssuerResult{Count: count}, nil
}

func (s *Service) CreateDefaultUserSessionIssuers(ctx context.Context, payload *gen.CreateDefaultUserSessionIssuersPayload) (*gen.CreateDefaultUserSessionIssuersResult, error) {
	if err := s.requireDefaultIssuerCreation(); err != nil {
		return nil, err
	}

	organizationIDs, err := repo.New(s.db).ListOrganizationsWithoutOrganizationUserSessionIssuer(ctx, repo.ListOrganizationsWithoutOrganizationUserSessionIssuerParams{
		Cursor: conv.PtrToPGText(payload.Cursor),
		// One more than a batch, so a full final batch returns no cursor.
		LimitValue: defaultIssuerBatchSize + 1,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organizations without an organization MCP sign-in").LogError(ctx, s.logger)
	}

	hasMore := len(organizationIDs) > defaultIssuerBatchSize
	if hasMore {
		organizationIDs = organizationIDs[:defaultIssuerBatchSize]
	}

	actor, displayName, _ := adminActor(ctx)
	result := &gen.CreateDefaultUserSessionIssuersResult{
		Processed:  0,
		Created:    0,
		Skipped:    0,
		Failures:   []*gen.DefaultUserSessionIssuerFailure{},
		NextCursor: nil,
	}
	for _, organizationID := range organizationIDs {
		// A cancelled request starts no more transactions; the page reruns
		// from the last cursor it received, and completed organizations are
		// skipped then.
		if err := ctx.Err(); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "request cancelled after %d organizations", result.Processed).LogWarn(ctx, s.logger)
		}
		result.Processed++
		created, err := usersessions.ProvisionOrganizationIssuer(ctx, s.db, s.audit, s.organizationIssuerHosts, organizationID, actor, displayName)
		switch {
		case err != nil:
			s.logger.ErrorContext(ctx, "create default organization MCP sign-in", attr.SlogOrganizationID(organizationID), attr.SlogError(err))
			result.Failures = append(result.Failures, &gen.DefaultUserSessionIssuerFailure{OrganizationID: organizationID, Error: err.Error()})
		case created:
			result.Created++
		default:
			result.Skipped++
		}
	}
	if hasMore {
		result.NextCursor = new(organizationIDs[len(organizationIDs)-1])
	}
	return result, nil
}

package admin

import (
	"context"
	"time"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/keys"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// maxPreviewedIdleAPIKeys caps the keys one dry run lists. Counts still cover
// every key.
const maxPreviewedIdleAPIKeys = 20_000

// SetIdleAPIKeyRevocation enables the idle API key revocation dry run and
// runs on demand, both with the job the daily run uses.
func (s *Service) SetIdleAPIKeyRevocation(job keys.IdleAPIKeyRevocation) {
	s.idleKeyRevocation = &job
}

// PreviewIdleAPIKeyRevocation lists the idle keys a run started now would act
// on, revoking nothing.
func (s *Service) PreviewIdleAPIKeyRevocation(ctx context.Context, _ *gen.PreviewIdleAPIKeyRevocationPayload) (*gen.AdminIdleAPIKeyRevocationPreview, error) {
	if s.idleKeyRevocation == nil {
		return nil, oops.E(oops.CodeUnavailable, nil, "idle api key revocation is not available on this server").LogWarn(ctx, s.logger)
	}
	preview, err := s.idleKeyRevocation.Preview(ctx, maxPreviewedIdleAPIKeys)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "preview idle api key revocation").LogError(ctx, s.logger)
	}

	organizations := make([]*gen.AdminIdleAPIKeyOrganization, 0, len(preview.Organizations))
	for _, organization := range preview.Organizations {
		idleKeys := make([]*gen.AdminIdleAPIKey, 0, len(organization.Keys))
		for _, key := range organization.Keys {
			var projectID *string
			if key.ProjectID.Valid {
				projectID = new(key.ProjectID.UUID.String())
			}
			idleKeys = append(idleKeys, &gen.AdminIdleAPIKey{
				ID:         key.ID.String(),
				Name:       key.Name,
				KeyPrefix:  key.KeyPrefix,
				ProjectID:  projectID,
				CreatedAt:  key.CreatedAt.UTC().Format(time.RFC3339),
				LastUsedAt: formatOptionalTime(key.LastUsedAt),
				ExpiresAt:  formatOptionalTime(key.ExpiresAt),
			})
		}
		organizations = append(organizations, &gen.AdminIdleAPIKeyOrganization{
			ID:          organization.ID,
			Slug:        organization.Slug,
			Name:        organization.Name,
			AccountType: organization.AccountType,
			Internal:    organization.Internal,
			Enforced:    organization.Enforced,
			IdleKeys:    organization.IdleKeys,
			Keys:        idleKeys,
		})
	}

	return &gen.AdminIdleAPIKeyRevocationPreview{
		AsOf:          preview.AsOf.UTC().Format(time.RFC3339Nano),
		IdleKeys:      preview.IdleKeys,
		Truncated:     preview.Truncated,
		Organizations: organizations,
	}, nil
}

// idleKeyRevocationRunSlack is how long a run on demand may take past its
// time and report budgets for the first count of idle keys, which no budget
// bounds.
const idleKeyRevocationRunSlack = 30 * time.Second

// RunIdleAPIKeyRevocation runs the idle API key revocation now, in the
// request, with the job the daily run uses: the kill switch and an audit log
// entry for each key apply as they do to a scheduled run. It
// returns every key it revoked, also when it stops on an error part way. Its
// log lines name the staff member who started it. The run is detached from the request, so a
// client that disconnects does not stop it part way. A scheduled run at the
// same time is safe: the revoke query checks the rule again, so no key is
// revoked twice.
func (s *Service) RunIdleAPIKeyRevocation(ctx context.Context, _ *gen.RunIdleAPIKeyRevocationPayload) (*gen.AdminIdleAPIKeyRevocationRun, error) {
	if s.idleKeyRevocation == nil {
		return nil, oops.E(oops.CodeUnavailable, nil, "idle api key revocation is not available on this server").LogWarn(ctx, s.logger)
	}
	_, _, operatorEmail := adminActor(ctx)
	logger := s.logger.With(attr.SlogAuthUserEmail(conv.PtrValOr(operatorEmail, "unknown")))

	if !s.idleKeyRevocationRunning.TryLock() {
		return nil, oops.E(oops.CodeConflict, nil, "an idle api key revocation run is already in progress").LogInfo(ctx, logger)
	}
	defer s.idleKeyRevocationRunning.Unlock()

	job := *s.idleKeyRevocation
	job.ListRevokedKeys = true
	// Each key's audit entry is the same as the daily run's: the system idle
	// revoker. Customers see why the key was revoked, authentication can still
	// tell the holder it was revoked for inactivity, and no staff identity
	// reaches a customer's audit log. The operator is on every log line the
	// run writes instead, including one per revoked key.
	job.Logger = logger
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), job.TimeBudget+job.ReportBudget+idleKeyRevocationRunSlack)
	defer cancel()

	logger.InfoContext(ctx, "staff started an idle api key revocation run")
	report, err := job.Run(runCtx)
	// Each page commits on its own, so a run that fails part way has still
	// revoked the keys before the failure. Those are returned, since a retry
	// no longer finds them idle and could not report them.
	if err != nil && report.Revoked == 0 {
		return nil, oops.E(oops.CodeUnexpected, err, "run idle api key revocation").LogError(ctx, logger)
	}
	if err != nil {
		logger.ErrorContext(ctx, "staff idle api key revocation run stopped on an error after revoking keys", attr.SlogError(err), attr.SlogIdleAPIKeysRevoked(report.Revoked))
	}
	logger.InfoContext(ctx, "staff idle api key revocation run finished", attr.SlogIdleAPIKeysRevoked(report.Revoked), attr.SlogIdleAPIKeysDryRun(report.DryRun))

	revokedKeys := make([]*gen.AdminRevokedIdleAPIKey, 0, len(report.RevokedKeys))
	for _, key := range report.RevokedKeys {
		var projectID *string
		if key.ProjectID.Valid {
			projectID = new(key.ProjectID.UUID.String())
		}
		revokedKeys = append(revokedKeys, &gen.AdminRevokedIdleAPIKey{
			OrganizationID:   key.OrganizationID,
			OrganizationSlug: key.OrganizationSlug,
			OrganizationName: key.OrganizationName,
			ID:               key.ID.String(),
			Name:             key.Name,
			KeyPrefix:        key.KeyPrefix,
			ProjectID:        projectID,
			CreatedAt:        key.CreatedAt.UTC().Format(time.RFC3339),
			LastUsedAt:       formatOptionalTime(key.LastUsedAt),
			ExpiresAt:        formatOptionalTime(key.ExpiresAt),
		})
	}
	return &gen.AdminIdleAPIKeyRevocationRun{
		Revoked:        report.Revoked,
		LoggedOnly:     report.DryRun,
		OutOfTime:      report.OutOfTime,
		StoppedOnError: err != nil,
		RevokedKeys:    revokedKeys,
	}, nil
}

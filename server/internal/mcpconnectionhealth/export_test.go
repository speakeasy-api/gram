package mcpconnectionhealth

import (
	"context"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"log/slog"
	"time"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
)

// SetProblemsDeadline shortens the suspected problems budget in tests.
func SetProblemsDeadline(s *Service, d time.Duration) { s.problemsDeadline = d }

// SetProjectFlightHooks observes the shared project read: started runs in it, joined after each caller joins, done when it ends.
func SetProjectFlightHooks(s *Service, started, joined, done func()) {
	s.flightStarted, s.flightJoined, s.flightDone = started, joined, done
}

// SetLogger replaces the service's logger in tests.
func SetLogger(s *Service, logger *slog.Logger) { s.logger = logger }

// SetAuthz replaces the service's authorization engine in tests.
func SetAuthz(s *Service, engine *authz.Engine) { s.authz = engine }

// SetProblemKeys replaces where the hidden problem key comes from.
func SetProblemKeys(s *Service, derive mcpconnectionattempts.DeriveKey) { s.problemKeys = derive }

// GroupProjectProblems is the project's read as its Overview groups it.
func GroupProjectProblems(ctx context.Context, s *Service, organizationID string, projectID uuid.UUID) (problems.Grouped, error) {
	return s.groupProblems(ctx, problems.ReadScope{OrganizationID: organizationID, ProjectID: projectID, WholeOrganization: false, IssuerID: uuid.Nil, IssuerServerIDs: nil}, time.Time{}, s.now())
}

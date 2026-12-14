package demoseed

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
)

// seeder holds what every seed phase needs: the tenant, the transaction's
// queries, and the run's clock. Every id, user, and email the seed writes is
// built from spec through the helpers below, so one body of Go serves the
// shared demo org, the local development org, and the safety test's
// adversarial tenant.
type seeder struct {
	spec Spec
	// catalog is the AI client catalog snapshot that names seeded connection apps.
	catalog *aivendors.Snapshot
	// enc stores the seeded client secrets and session tokens the way the
	// product does.
	enc Encryption
	// assistantIssuer is the deployment's signing issuer origin, without a
	// trailing slash. The seeded assistant trigger trust registration must
	// name it, or runtime provisioning in the project cannot find or create
	// its own registration.
	assistantIssuer string
	// serverURL is the deployment's own URL (GRAM_SERVER_URL). Linear's seeded
	// client is a metadata document Speakeasy serves there, and sign-ins
	// return to it.
	serverURL *url.URL
	// tx is the seed's transaction, which the value stores in enc write
	// through.
	tx     pgx.Tx
	q      *repo.Queries
	logger *slog.Logger
	// now is the Postgres transaction's now(), read once at the start of the
	// run, so Go-computed timestamps agree with any now() a query still uses
	// and ClickHouse rows line up with the Postgres ones. runAt can pin it
	// instead, so repeated runs generate the same rows.
	now time.Time
	// signalSequences joins synthetic readings to actual PostgreSQL message order.
	signalSequences map[int]int64
}

// orgID is the tenant's organization id.
func (s *seeder) orgID() string { return s.spec.OrgID }

// projectID is the tenant's single project.
func (s *seeder) projectID() uuid.UUID { return s.fixed("0000-4000-a000-000000000001") }

// fixed is one of the seed's fixed uuids: the tenant's prefix plus the given
// last four groups, e.g. s.fixed("0000-4000-a000-00000000f001").
func (s *seeder) fixed(rest string) uuid.UUID { return uuid.MustParse(s.spec.FixedUUID(rest)) }

// det is the deterministic uuid for a name, namespaced by the tenant:
// s.det("chat-1") replaces the old demo.det_uuid('gram-demo-chat-1').
func (s *seeder) det(name string) uuid.UUID { return detUUID(s.name(name)) }

// name namespaces a deterministic name (trace ids, hash inputs) by tenant:
// s.name("tooltrace-1-2") replaces the old 'gram-demo-tooltrace-1-2'.
func (s *seeder) name(name string) string { return s.spec.NameSeed + name }

// userID is a seeded user's id: s.userID("amara") is "user_demo_amara".
func (s *seeder) userID(handle string) string { return s.spec.UserPrefix + handle }

// email is a seeded user's email: s.email("amara") is "amara@demo.getgram.ai".
func (s *seeder) email(handle string) string { return handle + s.spec.EmailDomain }

// phase is one step of the Postgres seed, run in order inside one
// transaction. Each statement gets its own statement_timeout, so no single
// call has to fit the whole seed inside one timer.
type phase struct {
	name string
	run  func(context.Context) error
}

func (s *seeder) runPostgres(ctx context.Context) error {
	// The pool caps each statement at 60s (newDBClient). The purge's cascading
	// deletes run against prod-sized tables, so give every statement of this
	// transaction more room while still failing a wedged run.
	if err := s.q.SetSeedStatementTimeout(ctx); err != nil {
		return fmt.Errorf("raise statement timeout: %w", err)
	}

	if s.now.IsZero() {
		now, err := s.q.Now(ctx)
		if err != nil {
			return fmt.Errorf("read transaction time: %w", err)
		}
		s.now = now.Time
	}

	phases := []phase{
		{"preflight and org", s.seedOrg},
		{"roles and directory", s.seedRoles},
		{"deployment and connections", s.seedDeployment},
		{"mcp servers", s.seedServers},
		{"connection health", s.seedConnectionHealth},
		{"plugin servers", s.seedPluginServers},
		{"mcp server feedback", s.seedServerFeedback},
		{"prompts and skills", s.seedSkills},
		{"risk and chats", s.seedRiskAndChats},
		{"team memory eval corpus", s.seedMemoryEval},
		{"activity and billing", s.seedActivity},
		{"agent owner sessions", s.seedAgentOwnerSessions},
		{"signal conversations", s.seedSignalConversations},
		{"channels", s.seedChannels},
		{"device profiles", s.seedDeviceProfiles},
		{"fixture servers", s.seedFixtureServers},
		{"postflight", s.postflight},
	}
	for _, p := range phases {
		start := time.Now()
		if err := p.run(ctx); err != nil {
			s.logger.ErrorContext(ctx, fmt.Sprintf("demo seed phase %q failed after %s", p.name, time.Since(start).Round(time.Millisecond)), attr.SlogName(p.name), attr.SlogError(err))
			return fmt.Errorf("demo seed phase %q: %w", p.name, err)
		}
		s.logger.InfoContext(ctx, fmt.Sprintf("demo seed phase %q done in %s", p.name, time.Since(start).Round(time.Millisecond)), attr.SlogName(p.name))
	}
	return nil
}

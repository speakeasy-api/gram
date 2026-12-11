package lifecycleactivity

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	activityrepo "github.com/speakeasy-api/gram/server/internal/lifecycleactivity/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	signinsrepo "github.com/speakeasy-api/gram/server/internal/signins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// Exercise the generated aggregate queries against PostgreSQL, including rows
// that ordinary active-key listings hide, plus safe audit projections and
// statement-failure isolation. Fixtures stay in this test's cloned database.
func TestPostgresActivityIntegration(t *testing.T) {
	t.Parallel()

	env, cleanup, err := testenv.Launch(t.Context(), testenv.LaunchOptions{
		Postgres: true, Redis: false, ClickHouse: false, Temporal: false, Presidio: false,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	db, err := env.CloneTestDatabase(t, "lifecycle_activity")
	require.NoError(t, err)

	ctx := t.Context()
	fixtures := testrepo.New(db)
	keys := keysrepo.New(db)
	projects := projectsrepo.New(db)
	signins := signinsrepo.New(db)
	activity := activityrepo.New(db)
	from := time.Now().UTC().Truncate(time.Hour).Add(-12 * time.Hour)
	to := from.Add(24 * time.Hour)
	org := "org-activity-example"
	otherOrg := "org-activity-other"
	emptyOrg := "org-activity-empty"

	for _, organization := range []string{org, otherOrg, emptyOrg, "org-enriched-fixture", "org-audit-fixture", "org-email-enriched-fixture"} {
		require.NoError(t, fixtures.CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
			ID: organization, Name: "Activity example", Slug: organization,
			GramAccountType: "free", WorkosID: pgtype.Text{}, Whitelisted: false,
			FreeTrialStartedAt: pgtype.Timestamptz{Time: from, InfinityModifier: pgtype.Finite, Valid: true}, FreeTrialEndsAt: pgtype.Timestamptz{Time: to, InfinityModifier: pgtype.Finite, Valid: true},
			DisabledAt: pgtype.Timestamptz{}, CreatedAt: pgtype.Timestamptz{},
		}))
	}
	for _, user := range []string{"user-activity-first", "user-activity-second", "user-activity-other"} {
		_, err := usersrepo.New(db).UpsertUser(ctx, usersrepo.UpsertUserParams{
			ID: user, Email: user + "@example.com", DisplayName: "Activity example", PhotoUrl: pgtype.Text{}, Admin: false,
		})
		require.NoError(t, err)
	}
	firstProject, err := projects.CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "First", Slug: "first", OrganizationID: org,
	})
	require.NoError(t, err)
	secondProject, err := projects.CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Second", Slug: "second", OrganizationID: org,
	})
	require.NoError(t, err)
	otherProject, err := projects.CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Other", Slug: "other", OrganizationID: otherOrg,
	})
	require.NoError(t, err)

	// A project from another organization is schema-valid but must not qualify.
	// Distinct creators and projects exercise the absence of user/project filters.
	for _, fixture := range []struct {
		name    string
		org     string
		user    string
		project uuid.NullUUID
		at      pgtype.Timestamptz
		revoked bool
	}{
		{name: "first-project", org: org, user: "user-activity-first", project: uuid.NullUUID{UUID: firstProject.ID, Valid: true}, at: pgtype.Timestamptz{Time: from.Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "revoked-second-project", org: org, user: "user-activity-second", project: uuid.NullUUID{UUID: secondProject.ID, Valid: true}, at: pgtype.Timestamptz{Time: from.Add(2 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: true},
		{name: "organization-wide", org: org, user: "user-activity-second", project: uuid.NullUUID{}, at: pgtype.Timestamptz{Time: from.Add(3 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "mismatched-project", org: org, user: "user-activity-first", project: uuid.NullUUID{UUID: otherProject.ID, Valid: true}, at: pgtype.Timestamptz{Time: from.Add(4 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "other-tenant", org: otherOrg, user: "user-activity-other", project: uuid.NullUUID{UUID: otherProject.ID, Valid: true}, at: pgtype.Timestamptz{Time: from.Add(5 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "exclusive-end", org: org, user: "user-activity-first", project: uuid.NullUUID{}, at: pgtype.Timestamptz{Time: to, InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "stale", org: org, user: "user-activity-first", project: uuid.NullUUID{}, at: pgtype.Timestamptz{Time: from.Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "never-used", org: org, user: "user-activity-first", project: uuid.NullUUID{}, at: pgtype.Timestamptz{}, revoked: false},
	} {
		key, err := keys.CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
			OrganizationID: fixture.org, ProjectID: fixture.project, CreatedByUserID: fixture.user,
			Name: fixture.name, KeyPrefix: "test", KeyHash: "synthetic-" + fixture.name, Scopes: []string{"consumer"},
		})
		require.NoError(t, err, fixture.name)
		require.NoError(t, fixtures.SetAPIKeysLastAccessedAtFixture(ctx, testrepo.SetAPIKeysLastAccessedAtFixtureParams{
			LastAccessedAt: fixture.at, OrganizationID: fixture.org, Ids: []uuid.UUID{key.ID},
		}), fixture.name)
		if fixture.revoked {
			_, err := keys.DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: key.ID, OrganizationID: fixture.org})
			require.NoError(t, err, fixture.name)
		}
	}
	deleted, err := fixtures.SoftDeleteAttachmentProjectFixture(ctx, secondProject.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)

	for _, check := range []struct {
		name string
		org  string
		from time.Time
		to   time.Time
		want pgtype.Timestamptz
	}{
		{name: "all users and projects including organization key", org: org, from: from, to: to, want: pgtype.Timestamptz{Time: from.Add(3 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}},
		{name: "revoked key on deleted project survives at inclusive start", org: org, from: from.Add(2 * time.Hour), to: from.Add(3 * time.Hour), want: pgtype.Timestamptz{Time: from.Add(2 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}},
		{name: "mismatched project and other tenant excluded", org: org, from: from.Add(4 * time.Hour), to: from.Add(6 * time.Hour), want: pgtype.Timestamptz{}},
		{name: "other tenant independently observed", org: otherOrg, from: from, to: to, want: pgtype.Timestamptz{Time: from.Add(5 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}},
		{name: "empty organization", org: emptyOrg, from: from, to: to, want: pgtype.Timestamptz{}},
	} {
		got, err := activity.LatestAPIKeyActivity(ctx, activityrepo.LatestAPIKeyActivityParams{
			OrganizationID: check.org,
			ObservedFrom:   pgtype.Timestamptz{Time: check.from, InfinityModifier: pgtype.Finite, Valid: true},
			ObservedTo:     pgtype.Timestamptz{Time: check.to, InfinityModifier: pgtype.Finite, Valid: true},
		})
		require.NoError(t, err, check.name)
		require.Equal(t, check.want.Valid, got.Valid, check.name)
		if check.want.Valid {
			require.True(t, check.want.Time.Equal(got.Time), check.name)
		}
	}

	for _, fixture := range []struct {
		name     string
		org      string
		user     string
		provider pgtype.Timestamptz
		revoked  bool
	}{
		{name: "first-user", org: org, user: "user-activity-first", provider: pgtype.Timestamptz{Time: from.Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "revoked-second-user", org: org, user: "user-activity-second", provider: pgtype.Timestamptz{Time: from.Add(2 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: true},
		{name: "other-tenant", org: otherOrg, user: "user-activity-other", provider: pgtype.Timestamptz{Time: from.Add(4 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "exclusive-end", org: org, user: "user-activity-first", provider: pgtype.Timestamptz{Time: to, InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "stale-provider", org: org, user: "user-activity-first", provider: pgtype.Timestamptz{Time: from.Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, revoked: false},
		{name: "unknown-provider", org: org, user: "user-activity-first", provider: pgtype.Timestamptz{}, revoked: false},
	} {
		_, err := signins.UpsertSignIn(ctx, signinsrepo.UpsertSignInParams{
			UserID: fixture.user, OrganizationID: fixture.org, WorkosSessionID: "session-example-" + fixture.name,
			AuthenticatedAt:    pgtype.Timestamptz{Time: from.Add(5 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
			IdpAuthenticatedAt: fixture.provider, AuthenticationMethod: "SSO",
			IdpHostedDomain: pgtype.Text{}, IdpTenantID: pgtype.Text{}, VerifiedEmail: pgtype.Text{},
		})
		require.NoError(t, err, fixture.name)
		if fixture.revoked {
			revoked, err := signins.RevokeSignInsBySession(ctx, signinsrepo.RevokeSignInsBySessionParams{
				RevokeReason: pgtype.Text{String: "admin", Valid: true}, OrganizationIds: []string{fixture.org},
				UserID: fixture.user, WorkosSessionID: "session-example-" + fixture.name,
			})
			require.NoError(t, err, fixture.name)
			require.Len(t, revoked, 1, fixture.name)
		}
	}
	require.NoError(t, signins.MarkWorkOSSessionSignedOut(ctx, signinsrepo.MarkWorkOSSessionSignedOutParams{
		OrganizationID: org, UserID: "user-activity-first", WorkosSessionID: "session-example-tombstone",
	}))

	for _, check := range []struct {
		name string
		org  string
		from time.Time
		to   time.Time
		want pgtype.Timestamptz
	}{
		{name: "all users including revoked sign-in", org: org, from: from, to: to, want: pgtype.Timestamptz{Time: from.Add(2 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}},
		{name: "no local observation before end", org: org, from: from.Add(time.Hour), to: from.Add(2 * time.Hour), want: pgtype.Timestamptz{}},
		{name: "exchange time and signout tombstone are not sign-ins", org: org, from: from.Add(3 * time.Hour), to: from.Add(20 * time.Hour), want: pgtype.Timestamptz{}},
		{name: "other tenant independently observed", org: otherOrg, from: from, to: to, want: pgtype.Timestamptz{Time: from.Add(4 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}},
		{name: "empty organization", org: emptyOrg, from: from, to: to, want: pgtype.Timestamptz{}},
	} {
		got, err := activity.LatestSignInActivity(ctx, activityrepo.LatestSignInActivityParams{
			OrganizationID: check.org,
			ObservedFrom:   pgtype.Timestamptz{Time: check.from, InfinityModifier: pgtype.Finite, Valid: true},
			ObservedTo:     pgtype.Timestamptz{Time: check.to, InfinityModifier: pgtype.Finite, Valid: true},
		})
		require.NoError(t, err, check.name)
		require.Equal(t, check.want.Valid, got.Latest.Valid, check.name)
		if check.want.Valid {
			require.True(t, check.want.Time.Equal(got.Latest.Time), check.name)
		}
	}

	// The recurring reader works entirely from application sources. An absent
	// historical HTTP backend must not inject an unavailable required source.
	report, err := Read(ctx, Window{OrganizationID: org, From: from, To: to}, NewPostgresSources(db)...)
	require.NoError(t, err)
	names := make([]string, 0, len(report.Sources))
	for _, source := range report.Sources {
		names = append(names, source.Source)
	}
	require.ElementsMatch(t, []string{"configuration_audit", "security_audit", "api_key_last_access", "sign_in"}, names)

	t.Run("missing provider preserves verified positive", func(t *testing.T) {
		t.Parallel()
		observed, err := (&signInSource{db: db}).Read(ctx, Window{OrganizationID: org, From: from, To: to})
		require.NoError(t, err)
		require.True(t, from.Add(2*time.Hour).Equal(observed.Latest))
		require.False(t, observed.UnclassifiedLatest.IsZero())
		require.False(t, observed.Complete)
	})

	t.Run("inherited provider never backdates organization observation", func(t *testing.T) {
		t.Parallel()
		session := "session-inherited-fixture"
		for _, target := range []string{org, emptyOrg} {
			_, err := signins.UpsertSignIn(ctx, signinsrepo.UpsertSignInParams{
				OrganizationID: target, UserID: "user-activity-first", WorkosSessionID: session,
				AuthenticationMethod: "SSO", AuthenticatedAt: postgresBound(from), IdpAuthenticatedAt: postgresBound(from),
			})
			require.NoError(t, err)
		}
		earlier, err := (&signInSource{db: db}).Read(ctx, Window{OrganizationID: emptyOrg, From: from, To: from.Add(time.Hour)})
		require.NoError(t, err)
		require.True(t, earlier.Latest.IsZero())
		current, err := (&signInSource{db: db}).Read(ctx, Window{OrganizationID: emptyOrg, From: from, To: to})
		require.NoError(t, err)
		require.True(t, current.Latest.IsZero())
		require.True(t, from.Equal(current.UnclassifiedLatest))
		require.False(t, current.Complete)
	})

	t.Run("enriched signout retains provider authentication", func(t *testing.T) {
		t.Parallel()
		session := "session-enriched-signout-fixture"
		require.NoError(t, signins.MarkWorkOSSessionSignedOut(ctx, signinsrepo.MarkWorkOSSessionSignedOutParams{
			OrganizationID: "org-enriched-fixture", UserID: "user-activity-first", WorkosSessionID: session,
		}))
		at := from.Add(6 * time.Hour)
		_, err := signins.UpsertSignIn(ctx, signinsrepo.UpsertSignInParams{
			OrganizationID: "org-enriched-fixture", UserID: "user-activity-first", WorkosSessionID: session,
			AuthenticationMethod: "SSO", AuthenticatedAt: postgresBound(at), IdpAuthenticatedAt: postgresBound(at),
		})
		require.NoError(t, err)
		observed, err := (&signInSource{db: db}).Read(ctx, Window{OrganizationID: "org-enriched-fixture", From: from, To: to})
		require.NoError(t, err)
		require.True(t, at.Equal(observed.Latest))
		require.True(t, observed.Complete)
	})

	t.Run("email-enriched marker with unknown provider time stays unclassified", func(t *testing.T) {
		t.Parallel()
		organization := "org-email-enriched-fixture"
		session := "session-email-enriched-fixture"
		window := Window{OrganizationID: organization, From: from, To: to}
		source := &signInSource{db: db}
		require.NoError(t, signins.MarkWorkOSSessionSignedOut(ctx, signinsrepo.MarkWorkOSSessionSignedOutParams{
			OrganizationID: organization, UserID: "user-activity-first", WorkosSessionID: session,
		}))
		before, err := Read(ctx, window, source)
		require.NoError(t, err)
		require.Equal(t, SuccessfulEmpty, before.Sources[0].State)
		require.True(t, before.Sources[0].Complete)
		require.True(t, before.Sources[0].UnclassifiedLatest.IsZero())

		boundary := time.Now().UTC()

		// Upsert fills verified_email but retains the marker's empty method.
		// No provider timestamp is available; email presence proves enrichment,
		// not a customer-positive login time. The adapter returns timestamps only.
		_, err = signins.UpsertSignIn(ctx, signinsrepo.UpsertSignInParams{
			OrganizationID: organization, UserID: "user-activity-first", WorkosSessionID: session,
			AuthenticationMethod: "SSO", AuthenticatedAt: postgresBound(from.Add(6 * time.Hour)),
			VerifiedEmail: pgtype.Text{String: "activity-fixture@example.com", Valid: true},
		})
		require.NoError(t, err)
		after, err := Read(ctx, window, source)
		require.NoError(t, err)
		require.Equal(t, Unavailable, after.Sources[0].State)
		require.False(t, after.Sources[0].Complete)
		require.True(t, after.Sources[0].Latest.IsZero())
		require.True(t, after.Sources[0].UnclassifiedLatest.IsZero())
		// Marker creation precedes the exchange window. Neither window can
		// date the enrichment: both must remain incomplete without inventing
		// an observation at creation (or at an unrelated later update).
		for _, interval := range []Window{
			{OrganizationID: organization, From: from, To: boundary},
			{OrganizationID: organization, From: boundary, To: to},
		} {
			report, err := Read(ctx, interval, source)
			require.NoError(t, err)
			require.Equal(t, Unavailable, report.Sources[0].State)
			require.False(t, report.Sources[0].Complete)
			require.True(t, report.Sources[0].Latest.IsZero())
			require.True(t, report.Sources[0].UnclassifiedLatest.IsZero())
		}

		// Uncertain enrichment must not discard a different verified login.
		_, err = signins.UpsertSignIn(ctx, signinsrepo.UpsertSignInParams{
			OrganizationID: organization, UserID: "user-activity-first", WorkosSessionID: session + "-verified",
			AuthenticationMethod: "SSO", AuthenticatedAt: postgresBound(boundary),
			IdpAuthenticatedAt: postgresBound(boundary),
		})
		require.NoError(t, err)
		positive, err := Read(ctx, Window{OrganizationID: organization, From: boundary, To: to}, source)
		require.NoError(t, err)
		require.Equal(t, Positive, positive.Sources[0].State)
		require.False(t, positive.Sources[0].Complete)
		require.True(t, positive.Sources[0].UnclassifiedLatest.IsZero())
		require.True(t, after.Sources[0].StaffSupportLatest.IsZero())
	})

	t.Run("delegated actors do not exhaust either audit budget", func(t *testing.T) {
		t.Parallel()
		for index := range 2 {
			// Later sequence numbers put the human behind the old page budget.
			for _, actor := range []struct {
				kind  string
				count int32
				at    time.Time
			}{
				{"user", 1, from}, {"agent", auditPageSize * auditPageBudget / 2, from.Add(time.Hour)},
				{"workload", auditPageSize * auditPageBudget / 2, from.Add(time.Hour)},
			} {
				if index == 0 {
					require.NoError(t, activity.SeedLifecycleConfigurationAuditFixture(ctx, activityrepo.SeedLifecycleConfigurationAuditFixtureParams{
						OrganizationID: "org-audit-fixture", ActorType: actor.kind, CreatedAt: postgresBound(actor.at), RowCount: actor.count,
					}))
				} else {
					require.NoError(t, activity.SeedLifecycleSecurityAuditFixture(ctx, activityrepo.SeedLifecycleSecurityAuditFixtureParams{
						OrganizationID: "org-audit-fixture", ActorType: actor.kind, CreatedAt: postgresBound(actor.at), RowCount: actor.count,
					}))
				}
			}

			observed, err := NewPostgresSources(db)[index].Read(ctx, Window{OrganizationID: "org-audit-fixture", From: from, To: to})
			require.NoError(t, err)
			require.True(t, from.Equal(observed.Latest))
			require.True(t, observed.Complete)

			// PostgreSQL stores microseconds: an end 500ns after the human row
			// must include it; a start 500ns after it must not include it.
			observed, err = NewPostgresSources(db)[index].Read(ctx, Window{OrganizationID: "org-audit-fixture", From: from.Add(-time.Microsecond), To: from.Add(500 * time.Nanosecond)})
			require.NoError(t, err)
			require.True(t, from.Equal(observed.Latest))
			require.True(t, observed.Complete)
			observed, err = NewPostgresSources(db)[index].Read(ctx, Window{OrganizationID: "org-audit-fixture", From: from.Add(500 * time.Nanosecond), To: to})
			require.NoError(t, err)
			require.True(t, observed.Latest.IsZero())
			require.True(t, observed.Complete)
		}
	})

	t.Run("statement failure leaves sibling positive intact", func(t *testing.T) {
		t.Parallel()
		// Force sequential reuse of one connection: a real statement error must
		// not leave that connection in an aborted transaction for sibling reads.
		config := db.Config()
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
		pool, err := pgxpool.NewWithConfig(ctx, config)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		sources := NewPostgresSources(pool)
		sources[0] = &auditSource{name: "configuration_audit", list: func(ctx context.Context, _ auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
			_, err := activityrepo.New(pool).CheckLifecycleReadFailureFixture(ctx, 0)
			if err != nil {
				return nil, fmt.Errorf("injected PostgreSQL read failure: %w", err)
			}
			return nil, nil
		}}
		report, err := Read(ctx, Window{OrganizationID: org, From: from, To: to}, sources...)
		require.NoError(t, err)
		require.Equal(t, Unavailable, report.Sources[0].State)
		require.Equal(t, Positive, report.Sources[3].State)

	})

}

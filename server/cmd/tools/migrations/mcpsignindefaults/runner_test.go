package mcpsignindefaults_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/mcpsignindefaults"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const (
	day  = 24 * time.Hour
	week = mcpsignindefaults.InactivitySeconds
)

func TestClassify(t *testing.T) {
	t.Parallel()

	base := mcpsignindefaults.ClassifyIssuersRow{
		ID:                           uuid.New(),
		OrganizationID:               "org",
		ProjectOwned:                 true,
		FourteenDays:                 true,
		OneDay:                       false,
		HasInactivityTimeout:         false,
		SetupShapedSlug:              false,
		CreatedBySetup:               false,
		LimitsEdited:                 false,
		LiveSessionWithLongerTimeout: false,
	}
	with := func(change func(*mcpsignindefaults.ClassifyIssuersRow)) mcpsignindefaults.ClassifyIssuersRow {
		row := base
		change(&row)
		return row
	}
	for name, tc := range map[string]struct {
		row  mcpsignindefaults.ClassifyIssuersRow
		want mcpsignindefaults.Category
	}{
		"14 days":                      {base, mcpsignindefaults.CategoryFourteenDay},
		"14 days, edited":              {with(func(r *mcpsignindefaults.ClassifyIssuersRow) { r.LimitsEdited = true }), mcpsignindefaults.CategoryFourteenDay},
		"no organization":              {with(func(r *mcpsignindefaults.ClassifyIssuersRow) { r.OrganizationID = "" }), mcpsignindefaults.CategoryNoOrganization},
		"has a timeout":                {with(func(r *mcpsignindefaults.ClassifyIssuersRow) { r.HasInactivityTimeout = true }), mcpsignindefaults.CategoryAlreadyConfigured},
		"14 days, longer live timeout": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) { r.LiveSessionWithLongerTimeout = true }), mcpsignindefaults.CategoryDeferred},
		"setup, unedited": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) {
			r.FourteenDays = false
			r.OneDay = true
			r.CreatedBySetup = true
		}), mcpsignindefaults.CategoryUneditedSetup},
		"setup, edited": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) {
			r.FourteenDays = false
			r.OneDay = true
			r.CreatedBySetup = true
			r.LimitsEdited = true
		}), mcpsignindefaults.CategoryEditedSetup},
		"setup, organization-owned": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) {
			r.FourteenDays = false
			r.OneDay = true
			r.CreatedBySetup = true
			r.ProjectOwned = false
			r.SetupShapedSlug = true
		}), mcpsignindefaults.CategoryUnverifiedSetup},
		"setup-shaped slug only": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) {
			r.FourteenDays = false
			r.OneDay = true
			r.SetupShapedSlug = true
		}), mcpsignindefaults.CategoryUnverifiedSetup},
		"setup, longer live timeout": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) {
			r.FourteenDays = false
			r.OneDay = true
			r.CreatedBySetup = true
			r.LiveSessionWithLongerTimeout = true
		}), mcpsignindefaults.CategoryDeferred},
		"24 hours, not setup": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) {
			r.FourteenDays = false
			r.OneDay = true
		}), mcpsignindefaults.CategoryOther},
		"other length": {with(func(r *mcpsignindefaults.ClassifyIssuersRow) { r.FourteenDays = false }), mcpsignindefaults.CategoryOther},
	} {
		require.Equal(t, tc.want, mcpsignindefaults.Classify(tc.row), name)
	}
}

func TestRunMovesOldDefaultsAndKeepsDeliberateLengths(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)
	org := seedOrganization(t, ctx, pool)
	project := seedProject(t, ctx, pool, org)

	fourteenDay := seedIssuer(t, ctx, pool, org, project, "fourteen-day", 14*day, true)
	// 14-day sign-ins move whether or not their creation was audited.
	unauditedFourteenDay := seedIssuer(t, ctx, pool, org, project, "unaudited-fourteen-day", 14*day, false)
	guided := seedSetupIssuer(t, ctx, pool, org, project, "slack")
	// Renaming a guided sign-in, or changing its redirect hosts, is not a
	// limits edit, and the create entry still proves its origin.
	renamedGuided := seedSetupIssuer(t, ctx, pool, org, project, "github")
	auditUpdate(t, ctx, pool, org, renamedGuided, func(i *usersessionsrepo.UserSessionIssuer) { i.Slug = "team-sign-in" })
	redirectGuided := seedSetupIssuer(t, ctx, pool, org, project, "notion")
	auditUpdate(t, ctx, pool, org, redirectGuided, func(i *usersessionsrepo.UserSessionIssuer) { i.AllowedRedirectHosts = []string{"example.com"} })
	// An admin set 12 hours, then went back to 24: a deliberate choice.
	editedGuided := seedSetupIssuer(t, ctx, pool, org, project, "linear")
	auditUpdate(t, ctx, pool, org, editedGuided, func(i *usersessionsrepo.UserSessionIssuer) { i.SessionDuration = interval(12 * time.Hour) })
	auditUpdate(t, ctx, pool, org, editedGuided, func(i *usersessionsrepo.UserSessionIssuer) { i.SessionDuration = interval(day) })
	// Moved to another project in the organization without a limits edit:
	// the create entry and its server still prove its origin.
	movedGuided := seedSetupIssuer(t, ctx, pool, org, project, "zoom")
	otherProject := seedProject(t, ctx, pool, org)
	setIssuer(t, ctx, pool, movedGuided, func(i *usersessionsrepo.UserSessionIssuer) {
		i.ProjectID = uuid.NullUUID{UUID: otherProject, Valid: true}
	})
	// A quarter second short of 14 days is a different length.
	almostFourteenDays := seedIssuer(t, ctx, pool, org, project, "almost-fourteen-days", 14*day-250*time.Millisecond, true)
	// One year minus 346 days compares equal to 14 days, but its month part
	// can't be recorded in hours, so revert couldn't restore it.
	calendarFourteenDays := seedIssuer(t, ctx, pool, org, project, "calendar-fourteen-days", 14*day, true)
	setIssuer(t, ctx, pool, calendarFourteenDays, func(i *usersessionsrepo.UserSessionIssuer) {
		i.SessionDuration = pgtype.Interval{Microseconds: 0, Days: -346, Months: 12, Valid: true}
	})
	// A setup-shaped slug alone proves nothing: no server has that id.
	manualSetupShaped := seedIssuer(t, ctx, pool, org, project, "custom-setup-0123456789ab", day, true)
	// Renamed into a real server's setup slug after a manual 24-hour create.
	server := seedServer(t, ctx, pool, project)
	manualRenamed := seedIssuer(t, ctx, pool, org, project, "custom-day-sign-in", day, true)
	auditUpdate(t, ctx, pool, org, manualRenamed, func(i *usersessionsrepo.UserSessionIssuer) { i.Slug = "jira-setup-" + server.String()[24:] })
	// A real setup slug with no create entry: origin unknown.
	unauditedGuided := seedIssuer(t, ctx, pool, org, project, "asana-setup-"+seedServer(t, ctx, pool, project).String()[24:], day, false)
	customDay := seedIssuer(t, ctx, pool, org, project, "custom-day", day, true)
	thirtyDay := seedIssuer(t, ctx, pool, org, project, "thirty-day", 30*day, true)
	configured := seedIssuer(t, ctx, pool, org, project, "configured", 14*day, true)
	setIssuer(t, ctx, pool, configured, func(i *usersessionsrepo.UserSessionIssuer) {
		i.SessionInactivityTimeoutSeconds = pgtype.Int4{Int32: 3600, Valid: true}
	})
	deleted := seedIssuer(t, ctx, pool, org, project, "deleted", 14*day, true)
	setIssuer(t, ctx, pool, deleted, func(i *usersessionsrepo.UserSessionIssuer) { i.Deleted = true })
	// A live session recorded a 10-day timeout before the sign-in's timeout was
	// removed. Migrating would cut its next refresh window to 7 days.
	deferred := seedIssuer(t, ctx, pool, org, project, "deferred", 14*day, true)
	seedSession(t, ctx, pool, org, project, deferred, time.Now(), true, pgtype.Int4{Int32: int32((10 * day).Seconds()), Valid: true})

	wantBefore := mcpsignindefaults.IssuerCounts{
		AlreadyConfigured: 1,
		FourteenDay:       2,
		UneditedSetup:     4,
		EditedSetup:       1,
		UnverifiedSetup:   3,
		Deferred:          1,
		NoOrganization:    0,
		OtherFixedLength:  4,
	}

	// Any webhook the run tried to publish would fail it.
	require.NoError(t, testrepo.New(pool).RejectPublishOutboxWritesFixture(ctx))

	report, err := mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Preview, BatchSize: 2})
	require.NoError(t, err)
	require.Equal(t, wantBefore, report.Before)
	require.Zero(t, report.Changed)
	requireLimits(t, ctx, pool, fourteenDay, 14*day, nil)

	report, err = mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Apply, BatchSize: 2})
	require.NoError(t, err)
	require.EqualValues(t, 6, report.Changed)
	require.Zero(t, report.Skipped)
	require.Equal(t, wantBefore, report.Before)
	require.Equal(t, mcpsignindefaults.IssuerCounts{
		AlreadyConfigured: 7,
		FourteenDay:       0,
		UneditedSetup:     0,
		EditedSetup:       1,
		UnverifiedSetup:   3,
		Deferred:          1,
		NoOrganization:    0,
		OtherFixedLength:  4,
	}, report.After)

	inactivity := week
	for _, id := range []uuid.UUID{fourteenDay, unauditedFourteenDay, guided, renamedGuided, redirectGuided, movedGuided} {
		requireLimits(t, ctx, pool, id, mcpsignindefaults.MaximumDuration, &inactivity)
	}
	for id, length := range map[uuid.UUID]time.Duration{
		editedGuided:       day,
		manualSetupShaped:  day,
		manualRenamed:      day,
		unauditedGuided:    day,
		customDay:          day,
		thirtyDay:          30 * day,
		deleted:            14 * day,
		deferred:           14 * day,
		almostFourteenDays: 14*day - 250*time.Millisecond,
	} {
		requireLimits(t, ctx, pool, id, length, nil)
	}
	hour := 3600
	requireLimits(t, ctx, pool, configured, 14*day, &hour)
	require.EqualValues(t, 12, getIssuer(t, ctx, pool, calendarFourteenDays).SessionDuration.Months, "the calendar length is kept as stored")

	entries, err := mcpsignindefaults.New(pool).CountMigrationAuditEntriesFixture(ctx, mcpsignindefaults.CountMigrationAuditEntriesFixtureParams{
		SubjectID:              guided.String(),
		ActorID:                mcpsignindefaults.ActorID,
		BeforeHours:            "24",
		AfterHours:             "1080",
		AfterInactivitySeconds: "604800",
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, entries, "each change leaves one customer-visible audit entry")

	report, err = mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Apply, BatchSize: 2})
	require.NoError(t, err)
	require.Zero(t, report.Changed, "a second run changes nothing")
}

func TestRunRevertRestoresOnlyUntouchedSignInsAndCanReapply(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)
	org := seedOrganization(t, ctx, pool)
	project := seedProject(t, ctx, pool, org)

	guided := seedSetupIssuer(t, ctx, pool, org, project, "slack")
	fourteenDay := seedIssuer(t, ctx, pool, org, project, "fourteen-day", 14*day, true)
	adminChanged := seedIssuer(t, ctx, pool, org, project, "admin-changed", 14*day, true)

	report, err := mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Apply, BatchSize: 10})
	require.NoError(t, err)
	require.EqualValues(t, 3, report.Changed)

	// An admin edits one sign-in after the migration. Revert leaves it alone.
	twoDays := int((2 * day).Seconds())
	auditUpdate(t, ctx, pool, org, adminChanged, func(i *usersessionsrepo.UserSessionIssuer) {
		i.SessionInactivityTimeoutSeconds = pgtype.Int4{Int32: int32(twoDays), Valid: true}
	})

	report, err = mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Revert, BatchSize: 1})
	require.NoError(t, err)
	require.EqualValues(t, 2, report.Changed)
	requireLimits(t, ctx, pool, guided, day, nil)
	requireLimits(t, ctx, pool, fourteenDay, 14*day, nil)
	requireLimits(t, ctx, pool, adminChanged, mcpsignindefaults.MaximumDuration, &twoDays)

	report, err = mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Revert, BatchSize: 1})
	require.NoError(t, err)
	require.Zero(t, report.Changed, "a second revert changes nothing")

	// The migration's own entries are not administrator edits, so the
	// restored guided sign-in is eligible again.
	report, err = mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Apply, BatchSize: 10})
	require.NoError(t, err)
	require.EqualValues(t, 2, report.Changed)
	inactivity := week
	requireLimits(t, ctx, pool, guided, mcpsignindefaults.MaximumDuration, &inactivity)
}

func TestRunCountsSessionsByWhenTheyWereIssued(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)
	org := seedOrganization(t, ctx, pool)
	project := seedProject(t, ctx, pool, org)
	target := seedIssuer(t, ctx, pool, org, project, "fourteen-day", 14*day, true)
	kept := seedIssuer(t, ctx, pool, org, project, "thirty-day", 30*day, true)
	none := pgtype.Int4{Int32: 0, Valid: false}

	// Issued 8 days ago and not refreshed since: already past a 1-week
	// window, however recently its access token was used.
	seedSession(t, ctx, pool, org, project, target, time.Now().Add(-8*day), true, none)
	seedSession(t, ctx, pool, org, project, target, time.Now().Add(-3*day), true, none)
	// Without a refresh token the inactivity timeout never applies.
	seedSession(t, ctx, pool, org, project, target, time.Now().Add(-8*day), false, none)
	// A dashboard session has no refresh token, only a placeholder, and ends
	// with its access token.
	seedDashboardSession(t, ctx, pool, org, project, target, time.Now().Add(-8*day))
	// A session row without an organization still belongs to its sign-in's.
	seedSessionWithoutOrganization(t, ctx, pool, project, target, time.Now().Add(-9*day))
	// Sessions on sign-ins the migration keeps are not counted.
	seedSession(t, ctx, pool, org, project, kept, time.Now().Add(-8*day), true, none)

	report, err := mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: mcpsignindefaults.Preview, BatchSize: 10})
	require.NoError(t, err)
	require.Equal(t, mcpsignindefaults.SessionCounts{IssuedOver7DaysAgo: 2, IssuedWithin7Days: 1, Organizations: 1}, report.Sessions)
}

func seedOrganization(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()

	orgID := "org_" + uuid.NewString()
	_, err := orgrepo.New(pool).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:       orgID,
		Name:     "Test Org",
		Slug:     orgID,
		WorkosID: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)
	return orgID
}

func seedProject(t *testing.T, ctx context.Context, pool *pgxpool.Pool, organizationID string) uuid.UUID {
	t.Helper()

	slug := "p-" + uuid.NewString()[:8]
	project, err := projectsrepo.New(pool).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: slug, Slug: slug, OrganizationID: organizationID})
	require.NoError(t, err)
	return project.ID
}

func seedServer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, project uuid.UUID) uuid.UUID {
	t.Helper()

	id, err := mcpsignindefaults.New(pool).InsertMCPServerFixture(ctx, mcpsignindefaults.InsertMCPServerFixtureParams{ProjectID: project, Slug: "server-" + uuid.NewString()[:8]})
	require.NoError(t, err)
	return id
}

// seedSetupIssuer creates the 24-hour sign-in guided provider setup creates
// for a new MCP server, slug included, with its create entry.
func seedSetupIssuer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, org string, project uuid.UUID, provider string) uuid.UUID {
	t.Helper()

	server := seedServer(t, ctx, pool, project)
	return seedIssuer(t, ctx, pool, org, project, provider+"-setup-"+server.String()[24:], day, true)
}

// seedIssuer creates a project sign-in with a fixed length and, when audited,
// the create entry the management API writes.
func seedIssuer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, org string, project uuid.UUID, slug string, length time.Duration, audited bool) uuid.UUID {
	t.Helper()

	issuer, err := usersessionsrepo.New(pool).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          project,
		OrganizationID:     conv.ToPGText(org),
		Slug:               slug,
		AuthnChallengeMode: "interactive",
		SessionDuration:    interval(length),
	})
	require.NoError(t, err)
	if audited {
		err = audit.NewLogger(audit.WithoutOutbox()).LogUserSessionIssuerCreate(ctx, pool, audit.LogUserSessionIssuerCreateEvent{
			OrganizationID:                 org,
			ProjectID:                      project,
			Actor:                          urn.NewPrincipal(urn.PrincipalTypeUser, "user-1"),
			ActorDisplayName:               nil,
			ActorSlug:                      nil,
			UserSessionIssuerURN:           urn.NewUserSessionIssuer(issuer.ID),
			Slug:                           issuer.Slug,
			UserSessionIssuerSnapshotAfter: usersessions.UserSessionIssuerView(issuer),
		})
		require.NoError(t, err)
	}
	return issuer.ID
}

// auditUpdate changes a sign-in as an admin would and records the update
// entry the management API writes.
func auditUpdate(t *testing.T, ctx context.Context, pool *pgxpool.Pool, org string, id uuid.UUID, change func(*usersessionsrepo.UserSessionIssuer)) {
	t.Helper()

	before := getIssuer(t, ctx, pool, id)
	after := setIssuer(t, ctx, pool, id, change)
	err := audit.NewLogger(audit.WithoutOutbox()).LogUserSessionIssuerUpdate(ctx, pool, audit.LogUserSessionIssuerUpdateEvent{
		OrganizationID:                  org,
		ProjectID:                       before.ProjectID.UUID,
		Actor:                           urn.NewPrincipal(urn.PrincipalTypeUser, "admin-1"),
		ActorDisplayName:                nil,
		ActorSlug:                       nil,
		UserSessionIssuerURN:            urn.NewUserSessionIssuer(id),
		Slug:                            after.Slug,
		UserSessionIssuerSnapshotBefore: usersessions.UserSessionIssuerView(before),
		UserSessionIssuerSnapshotAfter:  usersessions.UserSessionIssuerView(after),
	})
	require.NoError(t, err)
}

func getIssuer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) usersessionsrepo.UserSessionIssuer {
	t.Helper()

	row, err := mcpsignindefaults.New(pool).GetIssuerFixture(ctx, id)
	require.NoError(t, err)
	return usersessionsrepo.UserSessionIssuer(row)
}

// setIssuer applies change to a sign-in's slug, limits, redirect hosts or
// deletion and returns the stored result.
func setIssuer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, change func(*usersessionsrepo.UserSessionIssuer)) usersessionsrepo.UserSessionIssuer {
	t.Helper()

	issuer := getIssuer(t, ctx, pool, id)
	change(&issuer)
	err := mcpsignindefaults.New(pool).SetIssuerFixture(ctx, mcpsignindefaults.SetIssuerFixtureParams{
		ProjectID:                       issuer.ProjectID.UUID,
		Slug:                            issuer.Slug,
		SessionDuration:                 issuer.SessionDuration,
		SessionInactivityTimeoutSeconds: issuer.SessionInactivityTimeoutSeconds,
		AllowedRedirectHosts:            issuer.AllowedRedirectHosts,
		Deleted:                         issuer.Deleted,
		ID:                              id,
	})
	require.NoError(t, err)
	return getIssuer(t, ctx, pool, id)
}

func seedSession(t *testing.T, ctx context.Context, pool *pgxpool.Pool, org string, project, issuer uuid.UUID, issuedAt time.Time, refreshable bool, recordedTimeout pgtype.Int4) {
	t.Helper()

	refreshHash := pgtype.Text{String: "", Valid: false}
	if refreshable {
		refreshHash = pgtype.Text{String: "fixture-hash-" + uuid.NewString(), Valid: true}
	}
	err := mcpsignindefaults.New(pool).InsertSessionFixture(ctx, mcpsignindefaults.InsertSessionFixtureParams{
		ProjectID:                       project,
		OrganizationID:                  pgtype.Text{String: org, Valid: true},
		UserSessionIssuerID:             issuer,
		Jti:                             uuid.NewString(),
		RefreshTokenHash:                refreshHash,
		SessionInactivityTimeoutSeconds: recordedTimeout,
		CreatedAt:                       pgtype.Timestamptz{Time: issuedAt, InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
}

func seedDashboardSession(t *testing.T, ctx context.Context, pool *pgxpool.Pool, org string, project, issuer uuid.UUID, issuedAt time.Time) {
	t.Helper()

	jti := uuid.NewString()
	err := mcpsignindefaults.New(pool).InsertSessionFixture(ctx, mcpsignindefaults.InsertSessionFixtureParams{
		ProjectID:                       project,
		OrganizationID:                  pgtype.Text{String: org, Valid: true},
		UserSessionIssuerID:             issuer,
		Jti:                             jti,
		RefreshTokenHash:                pgtype.Text{String: sessiontokens.DashboardMintRefreshTokenHashPrefix + ":" + jti, Valid: true},
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 0, Valid: false},
		CreatedAt:                       pgtype.Timestamptz{Time: issuedAt, InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
}

func seedSessionWithoutOrganization(t *testing.T, ctx context.Context, pool *pgxpool.Pool, project, issuer uuid.UUID, issuedAt time.Time) {
	t.Helper()

	err := mcpsignindefaults.New(pool).InsertSessionFixture(ctx, mcpsignindefaults.InsertSessionFixtureParams{
		ProjectID:                       project,
		OrganizationID:                  pgtype.Text{String: "", Valid: false},
		UserSessionIssuerID:             issuer,
		Jti:                             uuid.NewString(),
		RefreshTokenHash:                pgtype.Text{String: "fixture-hash-" + uuid.NewString(), Valid: true},
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 0, Valid: false},
		CreatedAt:                       pgtype.Timestamptz{Time: issuedAt, InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
}

func requireLimits(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, length time.Duration, inactivity *int) {
	t.Helper()

	issuer := getIssuer(t, ctx, pool, id)
	got := issuer.SessionDuration
	require.Equal(t, length.Microseconds(), got.Microseconds+int64(got.Days)*day.Microseconds(), "length of %s", id)
	if inactivity == nil {
		require.False(t, issuer.SessionInactivityTimeoutSeconds.Valid, "inactivity of %s", id)
		return
	}
	require.True(t, issuer.SessionInactivityTimeoutSeconds.Valid, "inactivity of %s", id)
	require.EqualValues(t, *inactivity, issuer.SessionInactivityTimeoutSeconds.Int32, "inactivity of %s", id)
}

func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Days: 0, Months: 0, Valid: true}
}

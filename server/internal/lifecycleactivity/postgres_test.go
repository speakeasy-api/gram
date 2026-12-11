package lifecycleactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/stretchr/testify/require"
)

func postgresWindow() Window {
	to := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	return Window{OrganizationID: "org_fixture", From: to.Add(-24 * time.Hour), To: to}
}

func postgresAuditRow(window Window, at time.Time) auditrepo.ListAuditLogsRow {
	return auditrepo.ListAuditLogsRow{
		Seq: 100, OrganizationID: window.OrganizationID, ActorID: "user_fixture",
		ActorType: "user", Action: "project:update",
		CreatedAt:     pgtype.Timestamptz{Time: at, Valid: true},
		ActingSurface: pgtype.Text{String: "channels", Valid: true},
	}
}

func TestPostgresAuditClassification(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	at := window.From.Add(time.Hour)
	tests := []struct {
		name            string
		change          func(*auditrepo.ListAuditLogsRow)
		customer, staff bool
	}{
		{"customer", func(r *auditrepo.ListAuditLogsRow) {}, true, false},
		{"ambiguous dashboard support", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "dashboard" }, false, false},
		{"ambiguous MCP impersonation", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "platform_mcp" }, false, false},
		{"different user and project", func(r *auditrepo.ListAuditLogsRow) {
			r.ActorID = "other_user"
			r.ProjectID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
		}, true, false},
		{"ambiguous assistant support", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "project_assistant" }, false, false},
		{"unknown surface", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "future_surface" }, false, false},
		{"historical attribution", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface = pgtype.Text{} }, false, false},
		{"api principal", func(r *auditrepo.ListAuditLogsRow) { r.ActorType = "api_key"; r.ActingSurface.String = "api_key" }, true, false},
		{"staff admin", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "admin" }, false, true},
		{"staff MCP", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "admin_mcp" }, false, true},
		{"break glass", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "platform_break_glass" }, false, true},
		{"internal staff", func(r *auditrepo.ListAuditLogsRow) { r.IsInternal = true; r.ActingSurface.String = "admin" }, false, true},
		{"internal maintenance", func(r *auditrepo.ListAuditLogsRow) { r.IsInternal = true }, false, false},
		{"system surface", func(r *auditrepo.ListAuditLogsRow) { r.ActingSurface.String = "system" }, false, false},
		{"legacy system principal", func(r *auditrepo.ListAuditLogsRow) { r.ActorID = "system" }, false, false},
		{"system principal", func(r *auditrepo.ListAuditLogsRow) { r.ActorType = "system" }, false, false},
		{"anonymous", func(r *auditrepo.ListAuditLogsRow) { r.ActorID = "" }, false, false},
		{"unknown principal", func(r *auditrepo.ListAuditLogsRow) { r.ActorType = "anonymous" }, false, false},
		{"other tenant", func(r *auditrepo.ListAuditLogsRow) { r.OrganizationID = "org_other" }, false, false},
		{"stale", func(r *auditrepo.ListAuditLogsRow) { r.CreatedAt.Time = window.From.Add(-time.Nanosecond) }, false, false},
		{"inclusive from", func(r *auditrepo.ListAuditLogsRow) { r.CreatedAt.Time = window.From }, true, false},
		{"exclusive to", func(r *auditrepo.ListAuditLogsRow) { r.CreatedAt.Time = window.To }, false, false},
		{"missing timestamp", func(r *auditrepo.ListAuditLogsRow) { r.CreatedAt.Valid = false }, false, false},
		{"infinity", func(r *auditrepo.ListAuditLogsRow) { r.CreatedAt.InfinityModifier = pgtype.Infinity }, false, false},
	}
	for _, tt := range tests {
		row := postgresAuditRow(window, at)
		tt.change(&row)
		source := &auditSource{name: "audit", list: func(ctx context.Context, p auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
			require.Equal(t, window.OrganizationID, p.OrganizationID, tt.name)
			require.False(t, p.ProjectID.Valid, tt.name)
			require.False(t, p.ActorID.Valid, tt.name)
			require.True(t, p.IncludeAssistantEvents, tt.name)
			require.True(t, p.IncludeInternalEvents, tt.name)
			require.Equal(t, "user", p.Origin.String, tt.name)
			require.Equal(t, window.From, p.CreatedFrom.Time, tt.name)
			require.Equal(t, window.To, p.CreatedTo.Time, tt.name)
			return []auditrepo.ListAuditLogsRow{row}, nil
		}}
		observation, err := source.Read(t.Context(), window)
		require.NoError(t, err, tt.name)
		incomplete := map[string]bool{"ambiguous MCP impersonation": true, "ambiguous dashboard support": true, "historical attribution": true, "ambiguous assistant support": true, "unknown surface": true, "anonymous": true, "unknown principal": true, "other tenant": true, "stale": true, "exclusive to": true, "missing timestamp": true, "infinity": true}
		require.Equal(t, !incomplete[tt.name], observation.Complete, tt.name)
		require.Equal(t, tt.customer, !observation.Latest.IsZero(), tt.name)
		require.Equal(t, tt.staff, !observation.StaffSupportLatest.IsZero(), tt.name)
		if tt.name == "ambiguous MCP impersonation" || tt.name == "ambiguous dashboard support" || tt.name == "ambiguous assistant support" || tt.name == "historical attribution" || tt.name == "unknown surface" {
			require.Equal(t, at, observation.UnclassifiedLatest, tt.name)
		} else {
			require.True(t, observation.UnclassifiedLatest.IsZero(), tt.name)
		}
	}
}

func TestPostgresAuditPaginationPreservesPositive(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	latest := window.From.Add(time.Hour)
	for _, fail := range []bool{false, true} {
		name := map[bool]string{false: "exhausted", true: "later page failed"}[fail]
		calls := 0
		source := &auditSource{name: "audit", list: func(ctx context.Context, p auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
			calls++
			if calls == 2 {
				require.Equal(t, int64(50), p.CursorSeq.Int64, name)
				if fail {
					return nil, errors.New("unavailable")
				}
				// Sequence order does not imply event time order.
				return []auditrepo.ListAuditLogsRow{postgresAuditRow(window, latest.Add(time.Hour))}, nil
			}
			rows := make([]auditrepo.ListAuditLogsRow, auditPageSize)
			for i := range rows {
				rows[i] = postgresAuditRow(window, latest)
				rows[i].Seq = int64(100 - i)
			}
			return rows, nil
		}}
		observation, err := source.Read(t.Context(), window)
		require.Equal(t, 2, calls, name)
		require.Equal(t, !fail, observation.Complete, name)
		if fail {
			require.Error(t, err, name)
			require.Equal(t, latest, observation.Latest, name)
		} else {
			require.NoError(t, err, name)
			require.Equal(t, latest.Add(time.Hour), observation.Latest, name)
		}
	}
}

func TestPostgresAuditBudgetAndCancellation(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	calls := 0
	source := &auditSource{name: "audit", list: func(ctx context.Context, p auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
		calls++
		rows := make([]auditrepo.ListAuditLogsRow, auditPageSize)
		for i := range rows {
			rows[i] = postgresAuditRow(window, window.From)
			rows[i].Seq = int64(10000 - calls*auditPageSize - i)
		}
		return rows, nil
	}}
	observation, err := source.Read(t.Context(), window)
	require.NoError(t, err)
	require.False(t, observation.Complete)
	require.Equal(t, auditPageBudget, calls)
	require.Equal(t, window.From, observation.Latest)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = source.Read(ctx, window)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, auditPageBudget, calls)
}

type postgresRow struct {
	timestamp    pgtype.Timestamptz
	unclassified pgtype.Timestamptz
	err          error
}

func (r postgresRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	timestamp, ok := dest[0].(*pgtype.Timestamptz)
	if !ok {
		return errors.New("unexpected timestamp destination")
	}
	*timestamp = r.timestamp
	if len(dest) > 1 {
		uncertain, ok := dest[1].(*pgtype.Timestamptz)
		if !ok {
			return errors.New("unexpected unclassified timestamp destination")
		}
		*uncertain = r.unclassified
	}
	return nil
}

type postgresDB struct {
	auditrepo.DBTX
	queryRow func(context.Context, string, ...any) pgx.Row
}

func (db postgresDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return db.queryRow(ctx, sql, args...)
}

func TestPostgresAPIKeyEvidence(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	at := window.From.Add(time.Hour)
	for _, test := range []struct {
		name     string
		stamp    pgtype.Timestamptz
		err      error
		positive bool
	}{
		{"authenticated use including downstream errors", pgtype.Timestamptz{Time: at, Valid: true}, nil, true},
		{"never used", pgtype.Timestamptz{}, nil, false},
		{"stale", pgtype.Timestamptz{Time: window.From.Add(-time.Hour), Valid: true}, nil, false},
		{"exclusive upper bound", pgtype.Timestamptz{Time: window.To, Valid: true}, nil, false},
		{"query failure", pgtype.Timestamptz{}, errors.New("unavailable"), false},
	} {
		db := postgresDB{queryRow: func(ctx context.Context, sql string, args ...any) pgx.Row {
			require.Equal(t, []any{window.OrganizationID, pgtype.Timestamptz{Time: window.From, Valid: true}, pgtype.Timestamptz{Time: window.To, Valid: true}}, args, test.name)
			require.Contains(t, sql, "k.organization_id = $1", test.name)
			require.Contains(t, sql, "p.organization_id = k.organization_id", test.name)
			require.Contains(t, sql, "k.project_id IS NULL", test.name)
			// Historical use survives soft deletion, expiration and principal/managed
			// key shapes. No secrets or project status are read.
			for _, absent := range []string{"deleted", "expires_at", "subject_urn", "key_hash", "key_prefix"} {
				require.NotContains(t, sql, absent, test.name)
			}
			require.Contains(t, sql, "SELECT max(k.last_accessed_at)", test.name)
			return postgresRow{timestamp: test.stamp, err: test.err}
		}}
		observation, err := (&apiKeySource{db: db}).Read(t.Context(), window)
		require.Equal(t, test.err == nil, err == nil, test.name)
		require.Equal(t, test.err == nil && !test.stamp.Valid, observation.Complete, test.name)
		require.True(t, observation.Latest.IsZero(), test.name)
		require.Equal(t, test.positive, !observation.UnclassifiedLatest.IsZero(), test.name)
	}
}

func TestPostgresAuditSourcesFailIndependently(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	failing := &auditSource{name: "configuration_audit", list: func(context.Context, auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
		return nil, errors.New("unavailable")
	}}
	positive := &auditSource{name: "security_audit", list: func(context.Context, auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
		return []auditrepo.ListAuditLogsRow{postgresAuditRow(window, window.From)}, nil
	}}
	report, err := Read(t.Context(), window, failing, positive)
	require.NoError(t, err)
	require.Equal(t, Unavailable, report.Sources[0].State)
	require.Equal(t, Positive, report.Sources[1].State)
	require.Equal(t, window.From, report.Sources[1].Latest)
	sources := NewPostgresSources(nil)
	require.Len(t, sources, 4)
	require.Equal(t, "configuration_audit", sources[0].Name())
	require.Equal(t, "security_audit", sources[1].Name())
	require.Equal(t, "api_key_last_access", sources[2].Name())
	require.Equal(t, "sign_in", sources[3].Name())
}

func TestPostgresSignInEvidence(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	for _, test := range []struct {
		name               string
		timestamp          pgtype.Timestamptz
		err                error
		positive, complete bool
	}{
		{"provider authenticated", pgtype.Timestamptz{Time: window.From, Valid: true}, nil, true, true},
		{"no retained provider time", pgtype.Timestamptz{}, nil, false, true},
		{"invalid provider time", pgtype.Timestamptz{Time: window.To, Valid: true}, nil, false, false},
		{"query failed", pgtype.Timestamptz{}, errors.New("unavailable"), false, false},
	} {
		source := &signInSource{db: postgresDB{queryRow: func(ctx context.Context, sql string, args ...any) pgx.Row {
			require.Equal(t, []any{pgtype.Timestamptz{Time: window.From, Valid: true}, pgtype.Timestamptz{Time: window.To, Valid: true}, window.OrganizationID}, args, test.name)
			require.Contains(t, sql, "organization_id = $3", test.name)
			require.Contains(t, sql, "max(idp_authenticated_at) FILTER", test.name)
			require.Contains(t, sql, "authentication_method <> ''", test.name)
			require.Contains(t, sql, "user_id <> ''", test.name)
			require.Contains(t, sql, "workos_session_id <> ''", test.name)
			require.NotContains(t, sql, "revoked_at", test.name)
			return postgresRow{timestamp: test.timestamp, err: test.err}
		}}}
		observed, err := source.Read(t.Context(), window)
		require.Equal(t, test.err == nil, err == nil, test.name)
		require.Equal(t, test.positive, !observed.Latest.IsZero(), test.name)
		require.Equal(t, test.complete, observed.Complete, test.name)
	}
}

func TestPostgresAuditMalformedRowsKeepPositiveIncomplete(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	valid := postgresAuditRow(window, window.From)
	invalid := postgresAuditRow(window, window.From)
	invalid.OrganizationID = ""
	source := &auditSource{name: "audit", list: func(context.Context, auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
		return []auditrepo.ListAuditLogsRow{valid, invalid}, nil
	}}
	report, err := Read(t.Context(), window, source)
	require.NoError(t, err)
	require.Equal(t, Positive, report.Sources[0].State)
	require.False(t, report.Sources[0].Complete)
	require.Equal(t, window.From, report.Sources[0].Latest)
}

func TestPostgresDashboardAmbiguityPreservesOtherEvidence(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	customer := postgresAuditRow(window, window.From.Add(time.Hour))
	staff := postgresAuditRow(window, window.From.Add(2*time.Hour))
	staff.ActingSurface.String = "admin"
	ambiguous := postgresAuditRow(window, window.From.Add(3*time.Hour))
	ambiguous.ActingSurface.String = "dashboard"
	mcp := ambiguous
	mcp.ActingSurface.String = "platform_mcp"
	mcp.CreatedAt.Time = window.From.Add(4 * time.Hour)
	source := &auditSource{name: "audit", list: func(context.Context, auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
		return []auditrepo.ListAuditLogsRow{ambiguous, mcp, staff, customer}, nil
	}}
	report, err := Read(t.Context(), window, source)
	require.NoError(t, err)
	require.Equal(t, Positive, report.Sources[0].State)
	require.Equal(t, customer.CreatedAt.Time, report.Sources[0].Latest)
	require.Equal(t, staff.CreatedAt.Time, report.Sources[0].StaffSupportLatest)
	require.Equal(t, mcp.CreatedAt.Time, report.Sources[0].UnclassifiedLatest)
	require.False(t, report.Sources[0].Complete)
	source.list = func(context.Context, auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
		return []auditrepo.ListAuditLogsRow{ambiguous, mcp}, nil
	}
	report, err = Read(t.Context(), window, source)
	require.NoError(t, err)
	require.Equal(t, Unavailable, report.Sources[0].State)
	require.Equal(t, mcp.CreatedAt.Time, report.Sources[0].UnclassifiedLatest)
	require.True(t, report.Sources[0].Latest.IsZero())
	require.True(t, report.Sources[0].StaffSupportLatest.IsZero())
}

func TestPostgresUnknownSignInTimesPreservePositive(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	for _, positive := range []bool{false, true} {
		stamp := pgtype.Timestamptz{}
		if positive {
			stamp = postgresBound(window.From)
		}
		source := &signInSource{db: postgresDB{queryRow: func(context.Context, string, ...any) pgx.Row {
			return postgresRow{timestamp: stamp, unclassified: postgresBound(window.From.Add(time.Hour))}
		}}}
		report, err := Read(t.Context(), window, source)
		require.NoError(t, err)
		expected := Unavailable
		if positive {
			expected = Positive
		}
		require.Equal(t, expected, report.Sources[0].State)
		require.False(t, report.Sources[0].Complete)
		require.Equal(t, window.From.Add(time.Hour), report.Sources[0].UnclassifiedLatest)
	}
}

func TestPostgresTimestampBounds(t *testing.T) {
	t.Parallel()
	window := postgresWindow()
	window.From = window.From.Add(500 * time.Nanosecond)
	window.To = window.To.Add(1500 * time.Nanosecond)
	for _, kind := range []string{"api_key", "sign_in"} {
		db := postgresDB{queryRow: func(_ context.Context, _ string, args ...any) pgx.Row {
			start, end := 1, 2
			if kind == "sign_in" {
				start, end = 0, 1
			}
			startStamp, ok := args[start].(pgtype.Timestamptz)
			require.True(t, ok)
			endStamp, ok := args[end].(pgtype.Timestamptz)
			require.True(t, ok)
			require.Equal(t, window.From.Truncate(time.Microsecond).Add(time.Microsecond), startStamp.Time)
			require.Equal(t, window.To.Truncate(time.Microsecond).Add(time.Microsecond), endStamp.Time)
			return postgresRow{}
		}}
		var source Source = &apiKeySource{db: db}
		if kind == "sign_in" {
			source = &signInSource{db: db}
		}
		_, err := source.Read(t.Context(), window)
		require.NoError(t, err)
	}
	require.Equal(t, window.From.Truncate(time.Microsecond), postgresBound(window.From.Truncate(time.Microsecond)).Time)
}

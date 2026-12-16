package lifecycleactivity

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/audit"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	activityrepo "github.com/speakeasy-api/gram/server/internal/lifecycleactivity/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Audit pages use the existing feed's fixed 51-row limit. Exhausting the budget
// is incomplete evidence, even if qualifying activity has already been found.
const auditPageSize = 51
const auditPageBudget = 20

type auditSource struct {
	name string
	list func(context.Context, auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error)
}

// NewPostgresSources returns independently failing configuration-audit,
// security-audit, API-key and sign-in evidence sources. A pool keeps statement
// failures from aborting sibling reads.
// No project or user selector is applied: persisted organization attribution
// covers org-scoped rows and every project, including soft-deleted projects.
func NewPostgresSources(db *pgxpool.Pool) []Source {
	return []Source{
		&auditSource{name: "configuration_audit", list: func(ctx context.Context, p auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
			rows, err := activityrepo.New(db).ListConfigurationActivity(ctx, activityrepo.ListConfigurationActivityParams{
				OrganizationID: p.OrganizationID, CursorSeq: p.CursorSeq,
				CreatedFrom: p.CreatedFrom, CreatedTo: p.CreatedTo,
			})
			result := make([]auditrepo.ListAuditLogsRow, 0, len(rows))
			for _, row := range rows {
				result = append(result, activityAuditRow(row))
			}
			if err != nil {
				return result, fmt.Errorf("list audit activity: %w", err)
			}
			return result, nil
		}},
		&auditSource{name: "security_audit", list: func(ctx context.Context, params auditrepo.ListAuditLogsParams) ([]auditrepo.ListAuditLogsRow, error) {
			rows, err := activityrepo.New(db).ListSecurityActivity(ctx, activityrepo.ListSecurityActivityParams{
				OrganizationID: params.OrganizationID, CursorSeq: params.CursorSeq,
				CreatedFrom: params.CreatedFrom, CreatedTo: params.CreatedTo,
			})
			result := make([]auditrepo.ListAuditLogsRow, 0, len(rows))
			for _, row := range rows {
				result = append(result, activityAuditRow(activityrepo.ListConfigurationActivityRow(row)))
			}
			if err != nil {
				return result, fmt.Errorf("list audit activity: %w", err)
			}
			return result, nil
		}},
		&apiKeySource{db: db},
		&signInSource{db: db},
	}
}

// Adapt the minimal evidence projection to the shared audit classification shape.
func activityAuditRow(row activityrepo.ListConfigurationActivityRow) auditrepo.ListAuditLogsRow {
	var result auditrepo.ListAuditLogsRow
	result.Seq = row.Seq
	result.OrganizationID = row.OrganizationID
	result.ActorID = row.ActorID
	result.ActorType = row.ActorType
	result.CreatedAt = row.CreatedAt
	result.ActingSurface = row.ActingSurface
	result.IsInternal = row.IsInternal
	return result

}

// pgx truncates timestamps to microseconds. Ceiling both bounds preserves the
// requested half-open interval over PostgreSQL's representable timestamps.
func postgresBound(t time.Time) pgtype.Timestamptz {
	rounded := t.Truncate(time.Microsecond)
	if rounded.Before(t) {
		rounded = rounded.Add(time.Microsecond)
	}
	return conv.ToPGTimestamptz(rounded)
}

func (s *auditSource) Name() string { return s.name }

func (s *auditSource) Read(ctx context.Context, window Window) (Observation, error) {
	var observation Observation
	incomplete := false
	params := auditrepo.ListAuditLogsParams{
		OrganizationID:         window.OrganizationID,
		ProjectID:              uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CursorSeq:              pgtype.Int8{Int64: 0, Valid: false},
		ActorID:                pgtype.Text{String: "", Valid: false},
		ActorType:              pgtype.Text{String: "", Valid: false},
		Action:                 pgtype.Text{String: "", Valid: false},
		SubjectType:            pgtype.Text{String: "", Valid: false},
		SubjectID:              pgtype.Text{String: "", Valid: false},
		SubjectIds:             nil,
		ActingSurface:          pgtype.Text{String: "", Valid: false},
		IncludeAssistantEvents: true,
		IncludeInternalEvents:  true,
		Origin:                 pgtype.Text{String: "user", Valid: true},
		CreatedFrom:            postgresBound(window.From),
		CreatedTo:              postgresBound(window.To),
	}
	for range auditPageBudget {
		if err := ctx.Err(); err != nil {
			return observation, fmt.Errorf("read audit evidence: %w", err)
		}
		rows, err := s.list(ctx, params)
		if err != nil {
			return observation, fmt.Errorf("read audit evidence: %w", err)
		}
		for _, row := range rows {
			if row.OrganizationID != window.OrganizationID || !validEvidenceTime(row.CreatedAt, window) || row.ActorID == "" {
				incomplete = true
				continue
			}
			surface := audit.Surface(row.ActingSurface.String)
			if surface == audit.SurfaceSystem || row.ActorType == string(urn.PrincipalTypeSystem) ||
				(row.ActorType == string(urn.PrincipalTypeUser) && row.ActorID == "system") {
				continue
			}
			// Audit rows are emitted after admission, not by anonymous requests or
			// failed authentication. Current securityevent writers record admitted
			// workload sign-ins and admission withdrawals, not auth failures. Restrict this adapter to human/API principals;
			// workload and agent evidence belongs to the complementary workload source.
			if row.ActorType == string(urn.PrincipalTypeAgent) || row.ActorType == string(urn.PrincipalTypeWorkload) {
				continue
			}
			if row.ActorType != string(urn.PrincipalTypeUser) && row.ActorType != string(urn.PrincipalTypeAPIKey) {
				incomplete = true
				continue
			}
			switch surface {
			case audit.SurfaceDashboard, audit.SurfaceAPIKey, audit.SurfacePlatformMCP,
				audit.SurfaceChannels, audit.SurfaceProjectAssistant, audit.SurfaceAdmin,
				audit.SurfaceAdminMCP, audit.SurfacePlatformBreakGlass:
			default:
				// A legacy or unknown surface cannot distinguish customer use from
				// maintenance or support. Preserve the observed activity without attribution.
				if !row.IsInternal {
					observation.UnclassifiedLatest = laterEvidence(observation.UnclassifiedLatest, row.CreatedAt.Time)
				}
				incomplete = true
				continue
			}
			if !row.ActingSurface.Valid {
				if !row.IsInternal {
					observation.UnclassifiedLatest = laterEvidence(observation.UnclassifiedLatest, row.CreatedAt.Time)
				}
				incomplete = true
				continue
			}
			if audit.IsStaffAdminSurface(surface) || surface == audit.SurfacePlatformBreakGlass {
				observation.StaffSupportLatest = laterEvidence(observation.StaffSupportLatest, row.CreatedAt.Time)
			} else if !row.IsInternal {
				// Dashboard, Platform MCP and assistant audits do not persist support or
				// impersonation provenance. These user surfaces cannot prove
				// customer rather than staff activity.
				if row.ActorType == string(urn.PrincipalTypeUser) && (surface == audit.SurfaceDashboard || surface == audit.SurfacePlatformMCP || surface == audit.SurfaceProjectAssistant) {
					observation.UnclassifiedLatest = laterEvidence(observation.UnclassifiedLatest, row.CreatedAt.Time)
					incomplete = true
					continue
				}
				observation.Latest = laterEvidence(observation.Latest, row.CreatedAt.Time)
			}
		}
		if len(rows) < auditPageSize {
			observation.Complete = !incomplete
			return observation, nil
		}
		cursor := rows[len(rows)-1].Seq
		if params.CursorSeq.Valid && cursor >= params.CursorSeq.Int64 {
			return observation, fmt.Errorf("audit evidence cursor did not advance")
		}
		params.CursorSeq = pgtype.Int8{Int64: cursor, Valid: true}
	}
	return observation, nil
}

type apiKeySource struct{ db auditrepo.DBTX }

func (s *apiKeySource) Name() string { return "api_key_last_access" }

// This is a last-use snapshot, not request history: touches are throttled to one
// minute and later use overwrites earlier use. It can conservatively defer
// shutdown, not prove exact admission or an empty historical interval. It does
// not contain staff/surface attribution. Revocation, expiry and project deletion
// do not erase valid historical use. Hard deletion does remove this evidence.
// Unlike the key-management list, this query includes principal and managed keys
// and revoked keys, and projects are not filtered by current live status.
// Only a timestamp crosses the database boundary; no key secrets are selected.
func (s *apiKeySource) Read(ctx context.Context, window Window) (Observation, error) {
	latest, err := activityrepo.New(s.db).LatestAPIKeyActivity(ctx, activityrepo.LatestAPIKeyActivityParams{
		OrganizationID: window.OrganizationID,
		ObservedFrom:   postgresBound(window.From),
		ObservedTo:     postgresBound(window.To),
	})
	if err != nil {
		return Observation{}, fmt.Errorf("read API key evidence: %w", err)
	}
	observation := timestampObservation(latest, window)
	observation.UnclassifiedLatest = observation.Latest
	if !observation.Latest.IsZero() {
		observation.Complete = false
	}
	observation.Latest = time.Time{}
	return observation, nil
}

func validEvidenceTime(timestamp pgtype.Timestamptz, window Window) bool {
	return timestamp.Valid && timestamp.InfinityModifier == pgtype.Finite && !timestamp.Time.IsZero() && !timestamp.Time.Before(window.From) && timestamp.Time.Before(window.To)
}

func laterEvidence(previous, candidate time.Time) time.Time {
	if candidate.After(previous) {
		return candidate
	}
	return previous
}

// signInSource reads existing WorkOS-authenticated sign-ins, not audit rows.
// RecordExchange resolves the WorkOS organization locally and excludes
// impersonation, absent sessions and mismatched organizations. Recording is
// best effort. This table also serves dashboard and MCP authorization flows;
// those flows are not separately persisted. Local policy may subsequently deny
// access, so a provider-authenticated exchange is not proof of local admission.
// idp_authenticated_at is the actual provider authentication time; the misleading
// authenticated_at is the exchange start and must not renew an old login.
// Sign-out tombstones have no method/provider time and are not sign-in evidence.
// Revocation after authentication does not erase historical activity.
// There is no org_sign_in_events table or existing aggregate reader in this
// checkout. Neither this snapshot nor audit stores establish retention coverage.
type signInSource struct{ db auditrepo.DBTX }

func (s *signInSource) Name() string { return "sign_in" }

func (s *signInSource) Read(ctx context.Context, window Window) (Observation, error) {
	latest, err := activityrepo.New(s.db).LatestSignInActivity(ctx, activityrepo.LatestSignInActivityParams{
		OrganizationID: window.OrganizationID,
		ObservedFrom:   postgresBound(window.From),
		ObservedTo:     postgresBound(window.To),
	})
	if err != nil {
		return Observation{}, fmt.Errorf("read sign-in evidence: %w", err)
	}
	observation := timestampObservation(latest.Latest, window)
	uncertain := timestampObservation(latest.UnclassifiedLatest, window)
	observation.UnclassifiedLatest = uncertain.Latest
	observation.Complete = observation.Complete && uncertain.Complete && !latest.UnclassifiedLatest.Valid && !latest.UncertainEnrichment
	return observation, nil
}

// timestampObservation distinguishes no stored timestamp from an invalid value.
// The query is exhausted in both cases, but invalid evidence is incomplete.
func timestampObservation(latest pgtype.Timestamptz, window Window) Observation {
	observation := Observation{Latest: time.Time{}, StaffSupportLatest: time.Time{}, UnclassifiedLatest: time.Time{}, Complete: true}
	if validEvidenceTime(latest, window) {
		observation.Latest = latest.Time
	} else if latest.Valid {
		observation.Complete = false
	}
	return observation
}

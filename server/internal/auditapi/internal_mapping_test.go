package auditapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	gen "github.com/speakeasy-api/gram/server/gen/auditlogs"
	goahttp "goa.design/goa/v3/http"

	auditHTTP "github.com/speakeasy-api/gram/server/gen/http/auditlogs/server"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/stretchr/testify/require"
)

func TestPublicResponseOmitsInternalClassification(t *testing.T) {
	t.Parallel()
	for _, internal := range []bool{false, true} {
		log, err := toAuditLog(repo.ListAuditLogsRow{IsInternal: internal}, audit.CategoryConfiguration)
		require.NoError(t, err)
		recorder := httptest.NewRecorder()
		result := &gen.ListAuditLogsResult{Logs: []*gen.AuditLog{log}, NextCursor: nil}
		require.NoError(t, auditHTTP.EncodeListResponse(goahttp.ResponseEncoder)(t.Context(), recorder, result))
		require.Equal(t, http.StatusOK, recorder.Code)
		var body struct {
			Logs []map[string]any `json:"logs"`
		}
		require.NoError(t, json.NewDecoder(recorder.Body).Decode(&body))
		require.Len(t, body.Logs, 1)
		require.NotContains(t, body.Logs[0], "is_internal")
	}
}

// The dashboard merges the configuration and security feeds by time, so two
// events in the same second keep their order only if the milliseconds survive.
func TestCreatedAtKeepsMilliseconds(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 7, 10, 29, 0, 900_123_000, time.UTC)
	log, err := toAuditLog(repo.ListAuditLogsRow{CreatedAt: pgtype.Timestamptz{Time: at, Valid: true}}, audit.CategorySecurity)
	require.NoError(t, err)
	require.Equal(t, "2026-01-07T10:29:00.900Z", log.CreatedAt)
	parsed, err := time.Parse(time.RFC3339, log.CreatedAt)
	require.NoError(t, err)
	require.Equal(t, at.Truncate(time.Millisecond), parsed)
}

package usersessions_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestRefreshUserSessionClientCIMD_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, seeded := newRefreshTestSetup(t, "refresh-support-issuer")
	backdateFetchedAt(t, ctx, ti, seeded.ID)
	ds.set(t, func(ds *cimdDocServer) {
		ds.etag = `"v1"`
		ds.doc["client_name"] = "Republished Client Name"
	})

	auditBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionUserSessionClientCIMDRefresh)
	require.NoError(t, err)

	_, err = ti.service.RefreshUserSessionClientCIMD(supportSessionContext(t, ctx), refreshPayload(seeded.ID.String()))
	requireOopsCode(t, err, oops.CodeForbidden)

	require.Equal(t, int64(0), ds.requests.Load(), "a refused refresh fetches nothing")
	auditAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionUserSessionClientCIMDRefresh)
	require.NoError(t, err)
	require.Equal(t, auditBefore, auditAfter)
}

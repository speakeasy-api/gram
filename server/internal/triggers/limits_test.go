package triggers_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authztest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestCreateTriggerPastProjectLimitReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = authztest.WithAdminGrants(ctx)
	for i := range bgtriggers.MaxTriggersPerProject {
		_, err := ti.service.CreateTriggerInstance(ctx, newCreatePayload(ti.environmentID, fmt.Sprintf("trigger-%d", i)))
		require.NoError(t, err)
	}

	_, err := ti.service.CreateTriggerInstance(ctx, newCreatePayload(ti.environmentID, "one-too-many"))
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "project has reached the limit of 100 triggers")
}

func TestCreateCronTriggerUnderMinimumIntervalReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = authztest.WithAdminGrants(ctx)
	payload := newCreatePayload(ti.environmentID, "every-minute")
	payload.DefinitionSlug = bgtriggers.DefinitionSlugCron
	payload.Config = map[string]any{"schedule": "*/1 * * * *"}

	_, err := ti.service.CreateTriggerInstance(ctx, payload)
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "cron schedules must fire at least 5m0s apart")

	items, err := ti.app.ListInstances(ctx, ti.projectID)
	require.NoError(t, err)
	require.Empty(t, items)
}

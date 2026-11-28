package chatsessions_test

import (
	"context"
	"log"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Redis: true})
	if err != nil {
		log.Fatalf("Failed to launch test infrastructure: %v", err)
	}

	infra = res
	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("Failed to cleanup test infrastructure: %v", err)
	}

	os.Exit(code)
}

// cacheOnlySessionChecker is a session manager built without a database, as
// this package's tests run against Redis alone. The manager's organization
// check needs a database, so this answers it instead: every organization is
// enabled.
type cacheOnlySessionChecker struct {
	*sessions.Manager
}

func (cacheOnlySessionChecker) CheckOrganizationEnabled(context.Context, string) error {
	return nil
}

func newTestManager(t *testing.T) (*chatsessions.Manager, *sessions.Manager) {
	t.Helper()

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	logger := testenv.NewLogger(t)
	sessionManager := sessions.NewManager(logger, testenv.NewTracerProvider(t), nil, redisClient, cache.SuffixNone, nil, nil, nil)
	return chatsessions.NewManager(logger, redisClient, "test-jwt-secret", cacheOnlySessionChecker{Manager: sessionManager}), sessionManager
}

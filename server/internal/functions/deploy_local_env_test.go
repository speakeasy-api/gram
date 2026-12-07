package functions

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLocalRunnerEnv_PassesOnlyAllowlistedVariables checks that the local
// runner process receives the allowlisted parent variables and its own
// function identity, and that a secret in the server's environment does not
// reach it.
func TestLocalRunnerEnv_PassesOnlyAllowlistedVariables(t *testing.T) {
	t.Parallel()

	const canary = "canary-secret-value-5f0c"
	parent := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/home/speakeasy",
		"TMPDIR=/tmp/speakeasy",
		"SSL_CERT_FILE=/etc/ssl/local.pem",
		"GRAM_LOG_PRETTY=true",
		"GRAM_ENCRYPTION_KEY=" + canary,
		"DATABASE_URL=postgres://user:" + canary + "@db.example.com/speakeasy",
		"AWS_SECRET_ACCESS_KEY=" + canary,
		"GRAM_FUNCTION_AUTH_SECRET=" + canary,
		"GRAM_PROJECT_ID=" + canary,
		"MALFORMED_ENTRY_WITHOUT_SEPARATOR",
	}
	serverURL, err := url.Parse("https://localhost:8080")
	require.NoError(t, err)
	deployment := localRunnerDeployment{
		BearerSecret: "bearer-secret",
		DeploymentID: "deployment-id",
		FunctionID:   "function-id",
		ProjectID:    "project-id",
		Runtime:      "nodejs:22",
	}

	env := localRunnerEnv(parent, serverURL, deployment)

	require.ElementsMatch(t, []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/home/speakeasy",
		"TMPDIR=/tmp/speakeasy",
		"SSL_CERT_FILE=/etc/ssl/local.pem",
		"GRAM_LOG_PRETTY=true",
		"GRAM_SERVER_URL=https://localhost:8080",
		"GRAM_FUNCTION_AUTH_SECRET=bearer-secret",
		"GRAM_PROJECT_ID=project-id",
		"GRAM_DEPLOYMENT_ID=deployment-id",
		"GRAM_FUNCTION_ID=function-id",
	}, env)
	for _, entry := range env {
		require.NotContains(t, entry, canary)
	}
}

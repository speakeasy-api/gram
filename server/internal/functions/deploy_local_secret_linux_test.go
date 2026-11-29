package functions_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// procScanFunction is function code that reports what it can see of the
// runner process: GRAM_FUNCTION_AUTH_SECRET in its own environment or in the
// environ and cmdline of any process in /proc, and whether it can open its
// parent's mem and maps.
const procScanFunction = `
import fs from "node:fs";

export async function handleToolCall() {
  const hits = [];
  if (process.env.GRAM_FUNCTION_AUTH_SECRET) {
    hits.push({ source: "process.env", value: process.env.GRAM_FUNCTION_AUTH_SECRET });
  }

  for (const pid of fs.readdirSync("/proc").filter((p) => /^\d+$/.test(p))) {
    for (const file of ["environ", "cmdline"]) {
      let raw;
      try {
        raw = fs.readFileSync("/proc/" + pid + "/" + file, "latin1");
      } catch {
        continue;
      }
      for (const entry of raw.split("\0")) {
        if (entry.startsWith("GRAM_FUNCTION_AUTH_SECRET=")) {
          hits.push({
            source: "/proc/" + pid + "/" + file,
            value: entry.slice("GRAM_FUNCTION_AUTH_SECRET=".length),
          });
        }
      }
    }
  }

  const parentReadable = {};
  for (const file of ["environ", "mem", "maps"]) {
    try {
      fs.closeSync(fs.openSync("/proc/" + process.ppid + "/" + file, "r"));
      parentReadable[file] = true;
    } catch {
      parentReadable[file] = false;
    }
  }

  return new Response(JSON.stringify({ hits, parentReadable }), {
    headers: { "Content-Type": "application/json" },
  });
}
`

type procScanHit struct {
	Source string `json:"source"`
	Value  string `json:"value"`
}

// TestLocalRunner_RunnerStateIsNotVisibleToFunctionCode checks that function
// code sees neither the runner's GRAM_FUNCTION_AUTH_SECRET nor the runner
// process's environ, mem and maps. The runner starts user code with an empty
// environment (guardian.NewCommand) and marks itself non-dumpable, so its
// /proc entries stay private even when both run as the same Unix user.
func TestLocalRunner_RunnerStateIsNotVisibleToFunctionCode(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)

	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	assetStore := assets.NewFSBlobStore(logger, root)
	serverURL, err := url.Parse("https://localhost:8080")
	require.NoError(t, err)

	runner := functions.NewLocalRunner(logger, testenv.NewTracerProvider(t), t.TempDir(), serverURL, assetStore)

	archive := buildLocalRunnerArchive(t, procScanFunction)
	assetURL := uploadLocalRunnerArchive(t, ctx, assetStore, archive)

	secret := base64.StdEncoding.EncodeToString([]byte("runner-secret-0123456789abcdefgh"))
	projectID, deploymentID, functionID, accessID := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	_, err = runner.Deploy(ctx, functions.RunnerDeployRequest{
		Version:      "dev",
		ProjectID:    projectID,
		DeploymentID: deploymentID,
		FunctionID:   functionID,
		AccessID:     accessID,
		Runtime:      functions.RuntimeNodeJS22,
		Assets: []functions.RunnerAsset{{
			AssetID:       uuid.New(),
			AssetURL:      assetURL,
			GuestPath:     "/data/code.zip",
			Mode:          0444,
			SHA256Sum:     "",
			ContentLength: int64(len(archive)),
			ContentType:   "application/zip",
		}},
		BearerSecret: secret,
	})
	require.NoError(t, err)

	req, err := runner.ToolCall(ctx, functions.RunnerToolCallRequest{
		RunnerBaseRequest: functions.RunnerBaseRequest{
			InvocationID:      uuid.New(),
			OrganizationID:    "org-123",
			OrganizationSlug:  "organization-123",
			ProjectID:         projectID,
			ProjectSlug:       "demo-project",
			DeploymentID:      deploymentID,
			FunctionsID:       functionID,
			FunctionsAccessID: accessID,
			Input:             json.RawMessage(`{}`),
			Environment:       map[string]string{},
		},
		ToolURN:  urn.NewTool(urn.ToolKindFunction, "demo", "scan"),
		ToolName: "scan",
	})
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { require.NoError(t, resp.Body.Close()) }()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	var result struct {
		Hits           []procScanHit   `json:"hits"`
		ParentReadable map[string]bool `json:"parentReadable"`
	}
	require.NoError(t, json.Unmarshal(body, &result))

	var found []procScanHit
	for _, hit := range result.Hits {
		if hit.Value == secret {
			found = append(found, hit)
		}
	}
	require.Empty(t, found, "function code can see the runner auth secret")
	require.Equal(t, map[string]bool{"environ": false, "mem": false, "maps": false}, result.ParentReadable)
}

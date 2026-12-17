package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A workload plugin with no organization blocks every gated action at run
// time, so the install refuses to render one.
func TestInstallWorkloadAuthRequiresAnOrganization(t *testing.T) {
	for name, org := range map[string][]string{
		"flag missing": nil,
		"flag empty":   {"--org="},
		"flag blank":   {"--org= "},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			args := append([]string{"--provider=claude-code", "--dir=" + dir, "--binary=/tmp/speakeasy-hooks", "--workload-auth"}, org...)

			require.Equal(t, 2, runInstall(args))

			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, entries, "nothing is rendered")
		})
	}
}

// With an organization, the rendered plugin carries both the setting and the
// organization the server holds the workload's token to.
func TestInstallWorkloadAuthWritesTheOrganization(t *testing.T) {
	t.Setenv("SPEAKEASY_AI_HOOKS_ORG_KEY", "shared-org-key")
	dir := t.TempDir()

	require.Equal(t, 0, runInstall([]string{"--provider=claude-code", "--dir=" + dir, "--binary=/tmp/speakeasy-hooks", "--workload-auth", "--org=org_01Hx7rQkPzT9sN3mVbJw2eYd"}))

	var found string
	require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "speakeasy.json" {
			found = path
		}
		return err
	}))
	require.NotEmpty(t, found)
	raw, err := os.ReadFile(found)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Equal(t, true, doc["workload_auth"])
	require.Equal(t, "org_01Hx7rQkPzT9sN3mVbJw2eYd", doc["org"])
	require.NotContains(t, doc, "hooks_api_key", "a workload plugin bakes no key")
}

// The success note names the project the plugin will send, so a default the
// agent has no grant for is visible at install time, and the project given is
// the one written to the plugin.
func TestInstallWorkloadAuthNamesTheProject(t *testing.T) {
	require.Contains(t, workloadInstallNote("default"), `project "default"`)
	require.Contains(t, workloadInstallNote("default"), "--project")
	require.Contains(t, workloadInstallNote("default"), "SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH=1")

	dir := t.TempDir()
	require.Equal(t, 0, runInstall([]string{"--provider=claude-code", "--dir=" + dir, "--binary=/tmp/speakeasy-hooks", "--workload-auth", "--org=org_01Hx7rQkPzT9sN3mVbJw2eYd", "--project=agents"}))
	var found string
	require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "speakeasy.json" {
			found = path
		}
		return err
	}))
	raw, err := os.ReadFile(found)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Equal(t, "agents", doc["project"])
}

// Without the setting, an organization stays optional.
func TestInstallWithoutWorkloadAuthNeedsNoOrganization(t *testing.T) {
	require.Equal(t, 0, runInstall([]string{"--provider=claude-code", "--dir=" + t.TempDir(), "--binary=/tmp/speakeasy-hooks"}))
}

package plugins

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func flatHooksFixture(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	const base = "testdata/legacy_hooks_prebootstrap/flat/"
	require.NoError(t, fs.WalkDir(preBootstrapHooksReference, strings.TrimSuffix(base, "/"), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		b, err := preBootstrapHooksReference.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read flat reference fixture: %w", err)
		}
		files[strings.TrimPrefix(name, base)] = bytes.ReplaceAll(b, []byte(flatFixtureAnnotation), nil)
		return nil
	}))
	return files
}

func TestFlatHooksMarketplaceKeepsBothPackageRootsResolvable(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{
		".cursor-plugin/marketplace.json": []byte(`{"name":"synthetic-marketplace","metadata":{"pluginRoot":"cursor-plugins"},"plugins":[{"name":"synthetic-example-observability-cursor","source":"synthetic-example-observability-cursor"},{"name":"example-mcp","source":"example-mcp"}]}`),
	}
	require.NoError(t, retargetFlatHooksMarketplace(files, "Synthetic Example"))
	var manifest marketplaceManifest
	require.NoError(t, json.Unmarshal(files[".cursor-plugin/marketplace.json"], &manifest))
	require.Equal(t, ".", manifest.Metadata.PluginRoot)
	require.Equal(t, "./synthetic-example-observability-cursor", manifest.Plugins[0].Source)
	require.Equal(t, "./cursor-plugins/example-mcp", manifest.Plugins[1].Source)
	for _, source := range []string{"../unexpected", "/unexpected", "nested/../unexpected"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			bad := map[string][]byte{".cursor-plugin/marketplace.json": []byte(strings.ReplaceAll(`{"metadata":{"pluginRoot":"cursor-plugins"},"plugins":[{"name":"synthetic-example-observability-cursor","source":"synthetic-example-observability-cursor"},{"name":"example-mcp","source":"REPLACE"}]}`, "REPLACE", source))}
			require.Error(t, retargetFlatHooksMarketplace(bad, "Synthetic Example"))
		})
	}
}

func TestFlatHooksStrictHistoricalProofAndCarry(t *testing.T) {
	t.Parallel()
	files := flatHooksFixture(t)
	proof, ok := completeFlatHooksArtifacts(files, "Synthetic Example")
	require.True(t, ok)
	require.Len(t, files, 6)
	require.Equal(t, "synthetic-hooks-key", proof.key)
	snapshot, err := verifiedHooksSnapshot(nil, "Synthetic Example", "org-synthetic-example", flatHooksLayout, []string{"claude", "cursor"}, true)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(snapshot, &fields))
	fields["flat_hooks_artifact_hash"] = proof.digest
	snapshot, err = json.Marshal(fields)
	require.NoError(t, err)
	dst := map[string][]byte{}
	_, carried := carryHooksSubtree(dst, files, snapshot, "New Organization Name")
	require.True(t, carried)
	require.Equal(t, files, dst)
	// Pure layout proof alone must not authorize a legacy publication.
	files[".claude-plugin/marketplace.json"] = []byte(`{"name":"synthetic-marketplace","plugins":[{"name":"synthetic-example-observability","source":"./synthetic-example-observability"}]}`)
	_, err = verifyLegacyHooksArtifacts(files, nil, "org-synthetic-example")
	require.Error(t, err)
	delete(files, ".claude-plugin/marketplace.json")
	for name := range files {
		t.Run("missing/"+name, func(t *testing.T) {
			t.Parallel()
			changed := maps.Clone(files)
			delete(changed, name)
			_, ok := completeFlatHooksArtifacts(changed, "Synthetic Example")
			require.False(t, ok)
			dst := map[string][]byte{}
			_, carried := carryHooksSubtree(dst, changed, snapshot, "Synthetic Example")
			require.False(t, carried)
			require.Empty(t, dst)
		})
		t.Run("modified/"+name, func(t *testing.T) {
			t.Parallel()
			changed := maps.Clone(files)
			changed[name] = append(bytes.Clone(changed[name]), []byte("\nunknown")...)
			_, ok := completeFlatHooksArtifacts(changed, "Synthetic Example")
			require.False(t, ok)
		})
	}
	for _, extra := range []string{"speakeasy.json", "hooks/bootstrap.sh", "extra.sh"} {
		changed := maps.Clone(files)
		changed["synthetic-example-observability/"+extra] = []byte("unexpected")
		_, ok := completeFlatHooksArtifacts(changed, "Synthetic Example")
		require.False(t, ok)
	}
	for _, change := range []struct{ old, new string }{
		{"synthetic-hooks-key", "another-key"},
		{"synthetic-project", "another-project"},
		{"https://hooks.example.invalid", "https://other.example.invalid"},
	} {
		mixed := maps.Clone(files)
		name := "synthetic-example-observability-cursor/hook.sh"
		mixed[name] = bytes.ReplaceAll(mixed[name], []byte(change.old), []byte(change.new))
		_, ok := completeFlatHooksArtifacts(mixed, "Synthetic Example")
		require.False(t, ok)
		changed := maps.Clone(files)
		for name, b := range changed {
			changed[name] = bytes.ReplaceAll(b, []byte(change.old), []byte(change.new))
		}
		require.False(t, completeRecordedFlatHooksArtifacts(changed, snapshot, "Synthetic Example"), "recorded authorization must not cover substituted bindings")
	}
}

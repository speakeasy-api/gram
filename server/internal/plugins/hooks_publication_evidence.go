package plugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

// retargetFlatHooksMarketplace keeps the held flat Cursor package resolvable
// alongside newly generated MCP packages under cursor-plugins. Call on shared
// outputs before hashing/copying them, only for the recorded flat layout.
func retargetFlatHooksMarketplace(files map[string][]byte, orgName string) error {
	const name = ".cursor-plugin/marketplace.json"
	var manifest marketplaceManifest
	if err := json.Unmarshal(files[name], &manifest); err != nil {
		return fmt.Errorf("decode flat Cursor marketplace: %w", err)
	}
	if manifest.Metadata == nil || manifest.Metadata.PluginRoot != cursorPluginRoot {
		return errors.New("flat Cursor marketplace has an unknown package root")
	}
	slug := naming.ObservabilitySlug(orgName) + "-cursor"
	found := false
	for i := range manifest.Plugins {
		entry := &manifest.Plugins[i]
		if entry.Source == "" || path.IsAbs(entry.Source) || path.Clean(entry.Source) != entry.Source || entry.Source == ".." || strings.HasPrefix(entry.Source, "../") {
			return errors.New("flat Cursor marketplace has an unknown package source")
		}
		if entry.Name == slug {
			if found || entry.Source != slug {
				return errors.New("flat Cursor marketplace has ambiguous observability entries")
			}
			entry.Source = "./" + slug
			found = true
		} else {
			entry.Source = "./" + path.Join(cursorPluginRoot, entry.Source)
		}
	}
	if !found {
		return errors.New("flat Cursor marketplace is missing its observability entry")
	}
	manifest.Metadata.PluginRoot = "."
	content, err := marshalJSON(manifest)
	if err != nil {
		return fmt.Errorf("encode flat Cursor marketplace: %w", err)
	}
	files[name] = content
	return nil
}

const flatHooksLayout = "flat-02712dc3df"

const preBootstrapHooksLayout = "pre-bootstrap-33ac912385"

func publishedHooksPlatform(connection repo.PluginGithubConnection, platform string) bool {
	if conv.FromPGTextOrEmpty[string](connection.PublishedHooksVersion) == "" {
		return false
	}
	platforms := naming.PublishedHooksPlatforms(connection.PublishedHooksConfig)
	return platforms == nil || slices.Contains(platforms, platform)
}

func hooksPlatformIncluded(cfg GenerateConfig, platform string) bool {
	return cfg.HooksAPIKey != "" && (cfg.publishedHooksPlatforms == nil || slices.Contains(cfg.publishedHooksPlatforms, platform))
}

func verifiedHooksSnapshot(snapshot []byte, orgName, orgID, layout string, platforms []string, present bool) ([]byte, error) {
	fields := map[string]any{}
	if len(snapshot) > 0 {
		if err := json.Unmarshal(snapshot, &fields); err != nil {
			return nil, fmt.Errorf("decode hooks publication metadata: %w", err)
		}
	}
	if fields == nil {
		fields = map[string]any{}
	}
	if present {
		fields["org_name"] = orgName
		fields["org_id"] = orgID
		fields["hooks_verified_layout"] = layout
		fields["hooks_published_platforms"] = platforms
		delete(fields, "hooks_verified_absent")
	} else {
		fields["hooks_verified_absent"] = true
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode hooks publication metadata: %w", err)
	}
	return encoded, nil
}

func hooksLayout(snapshot []byte) string {
	var metadata struct {
		Layout string `json:"hooks_verified_layout"`
	}
	_ = json.Unmarshal(snapshot, &metadata)
	return metadata.Layout
}

// The shipped pre-bootstrap Codex commands use a marketplace cache namespace,
// not PLUGIN_ROOT. A marketplace rename must retarget that known data parameter
// without upgrading the held runtime or inventing commands for an unknown layout.
func retargetPreBootstrapMarketplace(files map[string][]byte, snapshot []byte, orgName, marketplace string) error {
	var identity struct {
		OrgID string `json:"org_id"`
	}
	if json.Unmarshal(snapshot, &identity) != nil || !completePreBootstrapHooksArtifacts(files, orgName, identity.OrgID) {
		return errors.New("historical hooks artifacts are incomplete")
	}
	// Generator 16's proved bootstrap commands resolve their own package root,
	// not a marketplace cache namespace, so a marketplace rename is data-only.
	var metadata struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(files[naming.ObservabilitySlug(orgName)+"/.claude-plugin/plugin.json"], &metadata) == nil && strings.HasPrefix(metadata.Version, "0.16.") {
		return nil
	}
	name := naming.ObservabilitySlug(orgName) + "-codex/hooks/hooks.json"
	old := preBootstrapMarketplace.FindSubmatch(files[name])
	if len(old) != 2 {
		return errors.New("historical Codex marketplace namespace is unknown")
	}
	if string(old[1]) == marketplace {
		return nil
	}
	if !validMarketplaceName.MatchString(marketplace) {
		return errors.New("historical Codex marketplace target is invalid")
	}
	original := files[name]
	files[name] = bytes.ReplaceAll(original, []byte("/.codex/.tmp/marketplaces/"+string(old[1])+"/"), []byte("/.codex/.tmp/marketplaces/"+marketplace+"/"))
	if !completePreBootstrapHooksArtifacts(files, orgName, identity.OrgID) {
		files[name] = original
		return errors.New("historical Codex marketplace retarget could not be verified")
	}
	return nil
}

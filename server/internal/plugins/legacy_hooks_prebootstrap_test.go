package plugins

import (
	"bytes"
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

func preBootstrapFixture(t *testing.T, mode string) map[string][]byte {
	t.Helper()
	files := make(map[string][]byte)
	for _, layer := range []string{"default", mode} {
		prefix := "testdata/legacy_hooks_prebootstrap/" + layer + "/"
		if err := fs.WalkDir(preBootstrapHooksReference, strings.TrimSuffix(prefix, "/"), func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			b, err := preBootstrapHooksReference.ReadFile(name)
			if err != nil {
				return fmt.Errorf("read historical hooks fixture: %w", err)
			}
			files[strings.TrimPrefix(name, prefix)] = stripPreBootstrapFixtureAnnotations(b)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func TestPreBootstrapHooksHistoricalModes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "browser-login", "observability-mode", "observability-mode-browser-login"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			files := preBootstrapFixture(t, mode)
			if !completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
				t.Fatal("historical renderer output rejected")
			}
			for name := range files {
				if strings.Contains(name, "bootstrap") || strings.HasSuffix(name, "speakeasy.json") {
					t.Fatalf("unexpected newer asset %s", name)
				}
			}
			files["unrelated-mcp/.mcp.json"] = []byte(`{}`)
			if !completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
				t.Fatal("unrelated MCP plugin prevented proof")
			}
		})
	}
}

func TestPreBootstrapHooksEveryAssetRequired(t *testing.T) {
	t.Parallel()
	original := preBootstrapFixture(t, "default")
	for name := range original {
		t.Run("missing/"+name, func(t *testing.T) {
			t.Parallel()
			files := preBootstrapFixture(t, "default")
			delete(files, name)
			if completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
				t.Fatal("missing asset accepted")
			}
		})
		t.Run("modified/"+name, func(t *testing.T) {
			t.Parallel()
			files := preBootstrapFixture(t, "default")
			files[name] = append(bytes.Clone(files[name]), []byte("\n# unknown modification\n")...)
			if completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
				t.Fatal("unknown content accepted")
			}
		})
	}
}

func TestPreBootstrapHooksRejectsUnprovedIdentityAndLayout(t *testing.T) {
	t.Parallel()
	for _, identity := range []struct{ name, id string }{
		{"Synthetic Example", ""}, {"", "org-synthetic-example"}, {"Other Synthetic", "org-synthetic-example"}, {"Synthetic Example", "org-other-synthetic"},
	} {
		if completePreBootstrapHooksArtifacts(preBootstrapFixture(t, "default"), identity.name, identity.id) {
			t.Fatal("unproved identity accepted")
		}
	}
	for _, extra := range []string{"hooks/bootstrap.sh", "hooks/bootstrap.ps1", "speakeasy.json", "hooks/unknown.sh"} {
		files := preBootstrapFixture(t, "default")
		files["synthetic-example-observability/"+extra] = []byte("unknown")
		if completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
			t.Fatalf("unexpected asset %s accepted", extra)
		}
	}
	for _, platform := range []string{"synthetic-example-observability", "cursor-plugins/synthetic-example-observability-cursor", "synthetic-example-observability-codex"} {
		for _, script := range []string{"hook.sh", "auth_preflight.sh", "login.sh"} {
			files := preBootstrapFixture(t, "default")
			name := platform + "/hooks/" + script
			files[name] = bytes.ReplaceAll(files[name], []byte("gram_hooks_org_hint='org-synthetic-example'"), []byte(`gram_hooks_org_hint="${GRAM_HOOKS_ORG_ID:-org-synthetic-example}"`))
			if completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
				t.Fatalf("ambient org override accepted in %s", name)
			}
		}
	}
}

func TestPreBootstrapHooksKnownSubstitutions(t *testing.T) {
	t.Parallel()
	files := preBootstrapFixture(t, "browser-login")
	renamed := make(map[string][]byte)
	// The quoted org pin includes shell metacharacters deliberately. Validation
	// compares bytes against safe historical single-quote escaping, never shell.
	const orgID = "org-synthetic-'$(never-execute)'"
	replacements := strings.NewReplacer(
		"Synthetic Example", "Second Synthetic", "synthetic-example-observability", "second-synthetic-observability",
		"https://hooks.example.invalid", "http://localhost:9999", "synthetic-project", "second-project",
		"synthetic-hooks-key", "second-synthetic-key", "synthetic-marketplace", "second-marketplace", "0.13.1700000000", "0.13.0",
		"gram_hooks_org_hint='org-synthetic-example'", "gram_hooks_org_hint='"+strings.ReplaceAll(orgID, "'", `'\''`)+"'",
	)
	for name, b := range files {
		renamed[replacements.Replace(name)] = []byte(replacements.Replace(string(b)))
	}
	if !completePreBootstrapHooksArtifacts(renamed, "Second Synthetic", orgID) {
		t.Fatal("known parameter substitutions rejected")
	}
	for name, b := range renamed {
		if strings.HasSuffix(name, ".json") {
			renamed[name] = bytes.ReplaceAll(b, []byte("  "), nil)
		}
	}
	if !completePreBootstrapHooksArtifacts(renamed, "Second Synthetic", orgID) {
		t.Fatal("JSON whitespace should not affect proof")
	}
}

func TestPreBootstrapHooksRejectsChangedCommandsAndMetadata(t *testing.T) {
	t.Parallel()
	changes := []struct{ file, old, new string }{
		{"synthetic-example-observability/hooks/hooks.json", "$CLAUDE_PLUGIN_ROOT/hooks/hook.sh", "$CLAUDE_PLUGIN_ROOT/hooks/unknown.sh"},
		{"cursor-plugins/synthetic-example-observability-cursor/hooks/hooks.json", "$CURSOR_PLUGIN_ROOT/hooks/hook.sh", "$CURSOR_PLUGIN_ROOT/hooks/hook.sh; echo unsafe"},
		{"synthetic-example-observability-codex/hooks/hooks.json", "/hooks/hook_async.sh", "/hooks/missing.sh"},
		{"synthetic-example-observability-codex/.codex-plugin/plugin.json", "./hooks/hooks.json", "./other.json"},
		{"synthetic-example-observability/.claude-plugin/plugin.json", "0.13.1700000000", "0.14.1700000000"},
		{"synthetic-example-observability-codex/.codex-plugin/plugin.json", "0.13.1700000000", "0.13.1700000001"},
	}
	for _, change := range changes {
		t.Run(change.file+change.old, func(t *testing.T) {
			t.Parallel()
			files := preBootstrapFixture(t, "default")
			if !bytes.Contains(files[change.file], []byte(change.old)) {
				t.Fatal("mutation did not match fixture")
			}
			files[change.file] = bytes.ReplaceAll(files[change.file], []byte(change.old), []byte(change.new))
			if completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
				t.Fatal("changed declaration accepted")
			}
		})
	}
}

func TestPreBootstrapHooksRejectsMixedConfigurations(t *testing.T) {
	t.Parallel()
	for _, replacement := range []struct{ old, new string }{
		{"https://hooks.example.invalid", "https://other.example.invalid"},
		{"synthetic-project", "different-project"},
		{"synthetic-hooks-key", "different-synthetic-key"},
	} {
		files := preBootstrapFixture(t, "default")
		name := "cursor-plugins/synthetic-example-observability-cursor/hooks/auth_preflight.sh"
		files[name] = bytes.ReplaceAll(files[name], []byte(replacement.old), []byte(replacement.new))
		if completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
			t.Fatal("mixed platform configuration accepted")
		}
	}
	files := preBootstrapFixture(t, "default")
	for name, b := range files {
		files[name] = bytes.ReplaceAll(b, []byte("synthetic-project"), nil)
	}
	if !completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example") {
		t.Fatal("historical empty project rejected")
	}
}

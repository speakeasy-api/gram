package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/hooks/relay"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/conv"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

type legacyHooksCheck struct {
	rename    bool
	orgSlug   string
	flatProof *flatCredentialReference
}

// Historical packages require proof on carry. An approved replacement
// generates fresh credentials unless a slug collision forces a carry.
func (s *Service) approvedHooksReplacement(ctx context.Context, connection repo.PluginGithubConnection, orgID, orgSlug string, infos []PluginInfo) bool {
	version := conv.FromPGTextOrEmpty[string](connection.PublishedHooksVersion)
	replaceable := version == "13" || (version == "legacy" && hooksLayout(connection.PublishedHooksConfig) == flatHooksLayout)
	return replaceable && s.hooksRolloutEligible(ctx, orgID, orgSlug) &&
		!hooksPackagesCollide(infos, s.resolveOrganizationName(ctx, orgID, orgSlug))
}

// Unmarked historical carries and successful removals have the same metadata.
// Only a successful read of the bound repository can distinguish them. Shared
// agent policy retains the historical default; downloads and publication require
// positive artifact evidence.
func (s *Service) reconcileLegacyHooks(ctx context.Context, projectID uuid.UUID, orgID string, connection repo.PluginGithubConnection, check legacyHooksCheck) (repo.PluginGithubConnection, error) {
	version := conv.FromPGTextOrEmpty[string](connection.PublishedHooksVersion)
	// Generator 13 shipped the pre-bootstrap layout without a layout marker.
	// Verify its actual artifacts before choosing the historical carry path.
	unmarkedVersion13 := version == "13" && hooksLayout(connection.PublishedHooksConfig) == ""
	unrecorded := version == "" && connection.PublishedMcpFingerprints == nil && connection.PublishedHooksConfig == nil && !marketplacetokens.FromConnection(connection).Has() && conv.FromPGTextOrEmpty[string](connection.PublishedFingerprint) == ""
	recordedFlat := hooksLayout(connection.PublishedHooksConfig) == flatHooksLayout
	if version != "" && !unmarkedVersion13 && !recordedFlat {
		return connection, nil
	}
	var state struct {
		Absent bool `json:"hooks_verified_absent"`
	}
	if len(connection.PublishedHooksConfig) > 0 {
		if err := json.Unmarshal(connection.PublishedHooksConfig, &state); err != nil {
			return connection, fmt.Errorf("read legacy hooks publication state: %w", err)
		}
	}
	if state.Absent {
		if unmarkedVersion13 {
			return connection, legacyHooksVerificationIncomplete()
		}
		return connection, nil
	}
	settings, err := s.repo.GetMarketplaceSettings(ctx, projectID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return connection, fmt.Errorf("read legacy hooks project choice: %w", err)
	}
	// Explicit opt-outs remove immediately. Desired=true still requires artifact
	// verification for strict download and publication checks.
	if settings.ObservabilityEnabled.Valid && !settings.ObservabilityEnabled.Bool {
		return connection, nil
	}
	if s.github == nil {
		return connection, oops.E(oops.CodeFailedPrecondition, nil, "Verify the published observability packages before publishing this marketplace.")
	}
	binding, err := s.repo.GetPluginRepositoryBinding(ctx, projectID)
	if err != nil {
		return connection, s.repositoryResolutionError(ctx, err)
	}
	client, err := s.projectRepository(ctx, projectID, connection.RepoOwner, connection.RepoName)
	if err != nil {
		return connection, s.repositoryResolutionError(ctx, err)
	}
	files, err := client.GetRepoFiles(ctx, s.github.InstallationID, connection.RepoOwner, connection.RepoName, "main", func(path string) bool {
		return path == ".claude-plugin/marketplace.json" || strings.Contains(path, "-observability")
	})
	// New repositories are auto-initialized with main. An absent main ref is
	// not an empty writable tree: PushFiles cannot initialize a missing ref.
	// Reject it before a rename can persist settings that cannot be published.
	if errors.Is(err, ghclient.ErrRepoNotFound) {
		return connection, oops.E(oops.CodeFailedPrecondition, err, "The bound marketplace repository has no readable main branch. Restore its main branch before publishing or changing marketplace settings.")
	}
	emptyUnrecorded := unrecorded && err == nil && len(files) == 0
	if err != nil {
		return connection, oops.E(oops.CodeGatewayError, err, "verify legacy observability packages before publishing")
	}
	// Still require a bound, readable main before saving the new name.
	if check.rename && (recordedFlat || unmarkedVersion13) {
		infos, _, err := s.resolvePluginInfos(ctx, requireAddresses, projectID)
		if err != nil {
			return connection, err
		}
		if s.approvedHooksReplacement(ctx, connection, orgID, check.orgSlug, infos) {
			return connection, nil
		}
	}
	var proof legacyHooksProof
	if !emptyUnrecorded {
		flat, flatErr := s.verifyFlatHooksCredential(ctx, files, projectID, orgID, check.flatProof)
		if flatErr != nil {
			return connection, flatErr
		}
		proof, err = verifyLegacyHooksArtifactsWithFlat(files, connection.PublishedHooksConfig, orgID, flat)
		if err != nil {
			return connection, err
		}
	}
	if recordedFlat && (!proof.present || proof.layout != flatHooksLayout) {
		return connection, legacyHooksVerificationIncomplete()
	}
	if unmarkedVersion13 && (!proof.present || proof.layout != preBootstrapHooksLayout) {
		return connection, legacyHooksVerificationIncomplete()
	}
	verifiedSnapshot, err := verifiedHooksSnapshot(connection.PublishedHooksConfig, proof.orgName, orgID, proof.layout, proof.platforms, proof.present)
	if err != nil {
		return connection, fmt.Errorf("build verified hooks evidence: %w", err)
	}
	if proof.flatHash != "" {
		var fields map[string]any
		if err := json.Unmarshal(verifiedSnapshot, &fields); err != nil {
			return connection, fmt.Errorf("decode flat hooks snapshot: %w", err)
		}
		fields["flat_hooks_artifact_hash"] = proof.flatHash
		verifiedSnapshot, err = json.Marshal(fields)
		if err != nil {
			return connection, fmt.Errorf("encode flat hooks snapshot: %w", err)
		}
	}
	// Persist the verified layout without upgrading a versioned runtime. The
	// guarded snapshot prevents passive polls from rereading unchanged artifacts.
	recorded, err := s.repo.RecordVerifiedLegacyHooks(ctx, repo.RecordVerifiedLegacyHooksParams{
		ConnectionID: connection.ID, ProjectID: projectID, ExpectedUpdatedAt: connection.UpdatedAt, ExpectedHooksConfig: connection.PublishedHooksConfig,
		ExpectedHooksVersion: version, ExpectedMcpFingerprints: connection.PublishedMcpFingerprints, HasHooks: proof.present, VerifiedHooksConfig: verifiedSnapshot, ExpectedObservabilityEnabled: settings.ObservabilityEnabled,
		ExpectedBindingID: binding.ID, ExpectedRepositoryID: binding.RepositoryID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// This proof was already recorded or a concurrent reader recorded it. Accept only that
		// metadata-only change; never absorb a publication, replacement or choice change.
		latest, readErr := s.repo.GetGitHubConnection(ctx, projectID)
		latestBinding, bindingErr := s.repo.GetPluginRepositoryBinding(ctx, projectID)
		choice, choiceErr := s.repo.GetMarketplaceSettings(ctx, projectID)
		if errors.Is(choiceErr, pgx.ErrNoRows) {
			choiceErr = nil
		}
		version := connection.PublishedHooksVersion
		if proof.present && version.String == "" {
			version = conv.ToPGText("legacy")
		}
		if readErr == nil && bindingErr == nil && choiceErr == nil && latestBinding.ID == binding.ID && latestBinding.RepositoryID == binding.RepositoryID && latestBinding.InstallationID == binding.InstallationID && latestBinding.RepoOwner == binding.RepoOwner && latestBinding.RepoName == binding.RepoName && latestBinding.ProjectID == binding.ProjectID &&
			latest.ID == connection.ID && latest.RepoOwner == connection.RepoOwner && latest.RepoName == connection.RepoName && latest.InstallationID == connection.InstallationID &&
			latest.UpdatedAt == connection.UpdatedAt && latest.PublishedHooksVersion == version && latest.PublishedFingerprint == connection.PublishedFingerprint &&
			bytes.Equal(latest.PublishedMcpFingerprints, connection.PublishedMcpFingerprints) && choice.ObservabilityEnabled == settings.ObservabilityEnabled && equalHooksSnapshot(latest.PublishedHooksConfig, verifiedSnapshot) {
			return latest, nil
		}
		return connection, oops.E(oops.CodeConflict, err, "Marketplace publication changed during verification. Retry the operation.")
	}
	if err != nil {
		return connection, fmt.Errorf("record verified legacy hooks publication: %w", err)
	}
	return recorded, nil
}

// The bound manifest identifies candidates; generated deployment/runtime files
// corroborate them. An ordinary MCP name containing "-observability" is not
// evidence, and the organization's current display name is not historical identity.
type legacyHooksProof struct {
	present         bool
	orgName, layout string
	platforms       []string
	flatHash        string
}

func equalHooksSnapshot(a, b []byte) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}

func verifyLegacyHooksArtifacts(files map[string][]byte, snapshot []byte, orgID string) (legacyHooksProof, error) {
	var flat flatHooksArtifacts
	return verifyLegacyHooksArtifactsWithFlat(files, snapshot, orgID, flat)
}

// flat is supplied only after live database-backed credential validation.
func verifyLegacyHooksArtifactsWithFlat(files map[string][]byte, snapshot []byte, orgID string, flat flatHooksArtifacts) (legacyHooksProof, error) {
	var proof legacyHooksProof
	var manifest marketplaceManifest
	if err := json.Unmarshal(files[".claude-plugin/marketplace.json"], &manifest); err != nil {
		return proof, oops.E(oops.CodeFailedPrecondition, err, "Cannot verify the published marketplace manifest. No observability packages were changed.")
	}
	if manifest.Name == "" || manifest.Plugins == nil {
		return proof, oops.E(oops.CodeFailedPrecondition, nil, "The published marketplace manifest is incomplete. No observability packages were changed.")
	}
	provenName := ""
	knownRoots := map[string]bool{}
	for _, entry := range manifest.Plugins {
		if !strings.HasSuffix(entry.Name, "-observability") || path.Base(entry.Name) != entry.Name || entry.Source != "./"+entry.Name {
			continue
		}
		if !legacyGeneratedRootEvidence(files, entry.Name) {
			continue
		}
		orgName := strings.TrimSuffix(entry.Name, "-observability")
		if stored := naming.PublishedHooksOrgName(snapshot); naming.ObservabilitySlug(stored) == entry.Name {
			orgName = stored
		}
		var manifestMetadata claudePluginMeta
		if json.Unmarshal(files[entry.Name+"/.claude-plugin/plugin.json"], &manifestMetadata) == nil && strings.HasSuffix(manifestMetadata.DisplayName, " Observability") {
			historicalName := strings.TrimSuffix(manifestMetadata.DisplayName, " Observability")
			if naming.ObservabilitySlug(historicalName) == entry.Name {
				orgName = historicalName
			}
		}
		isFlat := flat.digest != "" && naming.ObservabilitySlug(flat.orgName) == entry.Name
		if isFlat {
			orgName = flat.orgName
		}
		var cfg relay.FileConfig
		bootstrap := json.Unmarshal(files[entry.Name+"/speakeasy.json"], &cfg) == nil && cfg.Org == orgID && completeLegacyHooksArtifacts(files, orgName)
		preBootstrap := !bootstrap && completePreBootstrapHooksArtifacts(files, orgName, orgID)
		if (!bootstrap && !preBootstrap && !isFlat) || provenName != "" {
			return proof, legacyHooksVerificationIncomplete()
		}
		proof.present = true
		proof.orgName = orgName
		proof.layout = "bootstrap"
		proof.platforms = []string{"claude", "cursor", "codex"}
		if isFlat {
			proof.layout = flatHooksLayout
			proof.platforms = []string{"claude", "cursor"}
			proof.flatHash = flat.digest
		} else if preBootstrap {
			proof.layout = preBootstrapHooksLayout
		} else {
			proof.platforms = append(proof.platforms, "opencode", "copilot")
			for _, platform := range []string{"openclaw", "pi", "vibe"} {
				for name := range files {
					if strings.HasPrefix(name, entry.Name+"-"+platform+"/") {
						proof.platforms = append(proof.platforms, platform)
						break
					}
				}
			}
		}
		provenName = orgName
		prefixes := allHooksSubtreePrefixes(orgName)
		if isFlat {
			prefixes = []string{entry.Name + "/", entry.Name + "-cursor/"}
		} else if preBootstrap {
			prefixes = []string{entry.Name + "/", cursorPluginRoot + "/" + entry.Name + "-cursor/", entry.Name + "-codex/"}
		}
		for _, prefix := range prefixes {
			knownRoots[strings.TrimSuffix(prefix, "/")] = true
		}
	}
	// Partial generated artifacts without a valid manifest entry (or under an
	// unknown layout) must block writes. Metadata/MCP files alone are ordinary
	// customer packages, regardless of their names, and do not enter this test.
	for name := range files {
		for _, suffix := range []string{"/hook.sh", "/hooks.json", "/speakeasy.json", "/hooks/hooks.json", "/hooks/bootstrap.sh", "/hooks/bootstrap.ps1", "/hooks/hook.sh", "/hooks/auth_preflight.sh", "/plugin/agenthooks.ts", "/openclaw.plugin.json", "/ai.mistral.vibe/hooks.toml", "/extensions/speakeasy-observability/index.ts"} {
			if !strings.HasSuffix(name, suffix) {
				continue
			}
			root := strings.TrimSuffix(name, suffix)
			if strings.Count(root, "/") > 0 && (!strings.HasPrefix(root, cursorPluginRoot+"/") || strings.Count(root, "/") != 1) {
				continue
			}
			if strings.Contains(path.Base(root), "-observability") && !knownRoots[root] {
				return proof, legacyHooksVerificationIncomplete()
			}
		}
	}
	return proof, nil
}

func legacyGeneratedRootEvidence(files map[string][]byte, root string) bool {
	for _, name := range []string{"hook.sh", "hooks.json", "speakeasy.json", "hooks/hooks.json", "hooks/bootstrap.sh", "hooks/bootstrap.ps1", "hooks/hook.sh", "hooks/auth_preflight.sh"} {
		if _, present := files[root+"/"+name]; present {
			return true
		}
	}
	return false
}

func legacyHooksVerificationIncomplete() error {
	return oops.E(oops.CodeFailedPrecondition, nil, "Published observability packages could not be verified completely. No packages were changed; verify the existing integration before publishing.")
}

// Flat senders predate org pins. The active key row, bound project and stored
// organization host must supply that missing authority; repository metadata and
// comments are never identity evidence. This read runs again for recorded flat
// layouts so revocation/expiry cannot be bypassed by a cached snapshot.
func (s *Service) verifyFlatHooksCredential(ctx context.Context, files map[string][]byte, projectID uuid.UUID, orgID string, flatProof *flatCredentialReference) (flatHooksArtifacts, error) {
	var empty flatHooksArtifacts
	var manifest marketplaceManifest
	if json.Unmarshal(files[".claude-plugin/marketplace.json"], &manifest) != nil {
		return empty, nil
	}
	var found flatHooksArtifacts
	for _, entry := range manifest.Plugins {
		if entry.Source != "./"+entry.Name || path.Base(entry.Name) != entry.Name {
			continue
		}
		var metadata claudePluginMeta
		if json.Unmarshal(files[entry.Name+"/.claude-plugin/plugin.json"], &metadata) != nil {
			continue
		}
		flat, ok := completeFlatHooksArtifacts(files, metadata.Author.Name)
		if !ok || naming.ObservabilitySlug(flat.orgName) != entry.Name {
			continue
		}
		if found.digest != "" {
			return empty, legacyHooksVerificationIncomplete()
		}
		hash, err := auth.GetAPIKeyHash(flat.key)
		if err != nil {
			return empty, legacyHooksVerificationIncomplete()
		}
		ref := flatCredentialReference{keyHash: hash, project: flat.project, server: flat.server}
		if err := s.checkFlatCredential(ctx, projectID, orgID, ref); err != nil {
			return empty, err
		}
		if flatProof != nil {
			*flatProof = ref
		}
		found = flat
	}
	return found, nil
}

// Keep only the lookup hash and repository claims. Recheck the live project
// and credential on every passive cache hit, including expiry and revocation.
type flatCredentialReference struct {
	keyHash, project, server string
}

func (s *Service) checkFlatCredential(ctx context.Context, projectID uuid.UUID, orgID string, ref flatCredentialReference) error {
	project, err := projectsrepo.New(s.db).GetProjectWithOrganizationMetadata(ctx, projectID)
	if err != nil || project.ID != orgID || project.ProjectSlug != ref.project || s.organizationServerURL(project.DefaultHost) != ref.server {
		return legacyHooksVerificationIncomplete()
	}
	key, err := keysrepo.New(s.db).GetAPIKeyByKeyHash(ctx, ref.keyHash)
	if err != nil || key.OrganizationID != orgID || !key.ProjectID.Valid || key.ProjectID.UUID != projectID || !slices.Contains(key.Scopes, auth.APIKeyScopeHooks.String()) || key.SubjectUrn.Valid || key.SupersededKitCredential {
		return legacyHooksVerificationIncomplete()
	}
	return nil
}

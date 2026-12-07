package agent_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func aiScanEnvelope(t *testing.T, poll *gen.GetPluginsResult) map[string]any {
	t.Helper()
	require.NotNil(t, poll.Configuration)
	envelope, ok := poll.Configuration.Config["ai_scan"].(map[string]any)
	require.True(t, ok, "plugin poll must carry the ai_scan envelope")
	return envelope
}

func servedTargetIDs(t *testing.T, envelope map[string]any) []string {
	t.Helper()
	targets, ok := envelope["targets"].([]any)
	require.True(t, ok)
	ids := make([]string, 0, len(targets))
	for _, target := range targets {
		entry, ok := target.(map[string]any)
		require.True(t, ok)
		id, ok := entry["id"].(string)
		require.True(t, ok)
		ids = append(ids, id)
	}
	return ids
}

func requireAiScanErrorCode(t *testing.T, err error, code oops.Code, msgAndArgs ...any) {
	t.Helper()
	var shareableErr *oops.ShareableError
	require.ErrorAs(t, err, &shareableErr, msgAndArgs...)
	require.Equal(t, code, shareableErr.Code, msgAndArgs...)
}

func chatgptDesktopPayload() *gen.UpsertAiScanTargetPayload {
	return &gen.UpsertAiScanTargetPayload{
		SessionToken: nil,
		ID:           "chatgpt-desktop",
		DisplayName:  "ChatGPT Desktop",
		Category:     "harness",
		Signatures: &gen.AiScanTargetSignatures{
			BundleIds:    []string{},
			Binaries:     []string{"chatgpt"},
			ConfigDirs:   []string{},
			ProcessNames: []string{},
		},
		VersionPlistKey: nil,
	}
}

// An organization's own definition under a linked id drops the product link.
func TestUpsertAiScanTargetUnlinksAProductReference(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	require.NoError(t, catalogseed.EnsureCatalog(ctx, ti.conn))

	// "claude" stands in for a built-in since removed from the registry.
	_, isBuiltin := aitargets.DefaultByID(aivendors.CompiledSnapshot(), "claude")
	require.False(t, isBuiltin)
	q := repo.New(ti.conn)
	linked, err := q.SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
		OrganizationID: ti.orgID,
		ID:             "claude",
		AiProductID:    conv.ToPGText("claude"),
		Status:         "unreviewed",
		Rationale:      conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)
	require.Equal(t, conv.ToPGText("claude"), linked.AiProductID)

	payload := chatgptDesktopPayload()
	payload.ID = "claude"
	_, err = ti.service.UpsertAiScanTarget(ctx, payload)
	require.NoError(t, err)

	rows, err := q.ListAIScanTargets(ctx, ti.orgID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].AiProductID.Valid, "an organization's own definition carries no product reference")
}

// defaultPayload builds an upsert payload from a compiled-in default, the
// way the dashboard writes one back.
func defaultPayload(t *testing.T, id string) *gen.UpsertAiScanTargetPayload {
	t.Helper()
	for _, target := range aitargets.Defaults(aivendors.CompiledSnapshot()) {
		if target.ID != id {
			continue
		}
		return &gen.UpsertAiScanTargetPayload{
			SessionToken: nil,
			ID:           target.ID,
			DisplayName:  target.DisplayName,
			Category:     string(target.Category),
			Signatures: &gen.AiScanTargetSignatures{
				BundleIds:    target.Signatures.BundleIDs,
				Binaries:     target.Signatures.Binaries,
				ConfigDirs:   target.Signatures.ConfigDirs,
				ProcessNames: target.Signatures.ProcessNames,
			},
			// Carried through, the way the dashboard does: a write under a
			// built-in's id must present that built-in unchanged, and dropping
			// the matchers here would read as an edit.
			GatewayClient: &gen.AiScanTargetGatewayClient{
				CimdVendorKeys:  target.GatewayClient.CIMDVendorKeys,
				OauthClientIds:  target.GatewayClient.OAuthClientIDs,
				ClientInfoNames: target.GatewayClient.ClientInfoNames,
			},
			VersionPlistKey: nil,
		}
	}
	t.Fatalf("no default target %q", id)
	return nil
}

func TestGetPluginsServesTheDefaultsToAnOrganizationWithNoTargets(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)

	poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)

	require.False(t, poll.Configuration.IsConfigured)
	envelope := aiScanEnvelope(t, poll)
	require.EqualValues(t, aitargets.SchemaVersion, envelope["schema_version"])
	require.EqualValues(t, builtinListVersion(), envelope["list_version"])
	require.NotEmpty(t, envelope["etag"])
	ids := servedTargetIDs(t, envelope)
	require.Len(t, ids, len(aitargets.Defaults(aivendors.CompiledSnapshot())))
	require.Equal(t, "aider", ids[0], "targets are served ordered by id")
}

func TestGetPluginsServesAIScanCatalogAlongsideAdminSettings(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	_, err := ti.service.UpdateConfiguration(ctx, &gen.UpdateConfigurationPayload{
		Config: map[string]any{"ai_scan_interval_seconds": 21600},
	})
	require.NoError(t, err)

	poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	require.True(t, poll.Configuration.IsConfigured)
	require.EqualValues(t, 21600, poll.Configuration.Config["ai_scan_interval_seconds"])
	aiScanEnvelope(t, poll)

	stored, err := ti.service.GetConfiguration(ctx, &gen.GetConfigurationPayload{})
	require.NoError(t, err)
	require.NotContains(t, stored.Config, "ai_scan")
}

func TestUpsertAiScanTargetAddsATargetAgentsReceive(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	before, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	created, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAiScanTargetCreate)
	require.NoError(t, err)

	result, err := ti.service.UpsertAiScanTarget(ctx, chatgptDesktopPayload())
	require.NoError(t, err)
	require.EqualValues(t, builtinListVersion(), result.ListVersion, "an edit changes the served targets and the ETag, not the version")
	require.Equal(t, "organization", result.Target.Origin)
	require.False(t, result.Target.Customized)
	require.NotNil(t, result.Target.CreatedAt)

	after, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	require.NotEqual(t, before.Etag, after.Etag, "a list change must move the poll etag")
	require.NotEqual(t, before.Configuration.Etag, after.Configuration.Etag)
	envelope := aiScanEnvelope(t, after)
	require.EqualValues(t, builtinListVersion(), envelope["list_version"])
	require.Contains(t, servedTargetIDs(t, envelope), "chatgpt-desktop")

	listed, err := ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, listed.Targets, len(aitargets.Defaults(aivendors.CompiledSnapshot()))+1)
	require.EqualValues(t, builtinListVersion(), listed.ListVersion)

	createdAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAiScanTargetCreate)
	require.NoError(t, err)
	require.Equal(t, created+1, createdAfter)
	entry, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionAiScanTargetCreate)
	require.NoError(t, err)
	require.Equal(t, ti.orgID+"/chatgpt-desktop", entry.SubjectID)
}

// TestUpsertAiScanTargetRecordsARowForADefaultAndDeleteDropsIt: a write under
// a built-in's id stores the organization's row for it and nothing else — the
// definition stays compiled in, and the target is probed for either way
// because it is in the inventory either way. Deleting the row drops the
// customization and leaves the built-in exactly as it shipped.
func TestUpsertAiScanTargetRecordsARowForADefaultAndDeleteDropsIt(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	updated, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAiScanTargetUpdate)
	require.NoError(t, err)
	deleted, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAiScanTargetDelete)
	require.NoError(t, err)

	// The row a built-in carries is written by the access-decision endpoint,
	// which is the only thing an organization can record about one. Upsert
	// refuses a built-in outright, so the row is seeded here the way that
	// endpoint seeds it.
	_, err = repo.New(ti.conn).SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
		OrganizationID: ti.orgID,
		ID:             "aider",
		Status:         "blocked",
		Rationale:      conv.ToPGTextEmpty("not approved"),
	})
	require.NoError(t, err)

	poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	envelope := aiScanEnvelope(t, poll)
	require.Contains(t, servedTargetIDs(t, envelope), "aider", "a built-in with a row is still in the inventory, so it is still probed for")
	require.EqualValues(t, builtinListVersion(), envelope["list_version"])

	listed, err := ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, listed.Targets, len(aitargets.Defaults(aivendors.CompiledSnapshot())), "a default carrying a decision stays in the list")
	for _, entry := range listed.Targets {
		if entry.ID == "aider" {
			require.True(t, entry.Customized, "a row makes the built-in customized")
		}
	}
	updatedAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAiScanTargetUpdate)
	require.NoError(t, err)
	require.Equal(t, updated, updatedAfter, "seeding the row directly is not an upsert, so no update is logged")

	restored, err := ti.service.DeleteAiScanTarget(ctx, &gen.DeleteAiScanTargetPayload{SessionToken: nil, ID: "aider"})
	require.NoError(t, err)
	require.EqualValues(t, builtinListVersion(), restored.ListVersion)

	listed, err = ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, listed.Targets, len(aitargets.Defaults(aivendors.CompiledSnapshot())))
	for _, entry := range listed.Targets {
		if entry.ID == "aider" {
			require.False(t, entry.Customized, "dropping the row leaves the built-in as it shipped")
		}
	}
	poll, err = ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	require.Contains(t, servedTargetIDs(t, aiScanEnvelope(t, poll)), "aider")
	deletedAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAiScanTargetDelete)
	require.NoError(t, err)
	require.Equal(t, deleted+1, deletedAfter)
}

// firstDefaultWithGatewayMatchers picks a built-in that names a gateway caller.
// Which one that is moves as the registry grows — a vendor key is claimed only
// when the vendor publishes exactly one product — so the test asks rather than
// naming a product.
func firstDefaultWithGatewayMatchers() (aitargets.Target, bool) {
	for _, target := range aitargets.Defaults(aivendors.CompiledSnapshot()) {
		if !target.GatewayClient.IsZero() {
			return target, true
		}
	}
	return aitargets.ZeroTarget(), false
}

// A custom target keeps its matchers the same way, so an older client editing
// a display name cannot silently drop what a block rests on.
func TestUpsertAiScanTargetKeepsACustomTargetsMatchersWhenTheFieldIsOmitted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	payload := chatgptDesktopPayload()
	payload.GatewayClient = &gen.AiScanTargetGatewayClient{
		CimdVendorKeys:  nil,
		OauthClientIds:  nil,
		ClientInfoNames: []string{"acme-desktop"},
	}
	_, err := ti.service.UpsertAiScanTarget(ctx, payload)
	require.NoError(t, err)

	renamed := chatgptDesktopPayload()
	renamed.DisplayName = "Acme Desktop"
	renamed.GatewayClient = nil
	result, err := ti.service.UpsertAiScanTarget(ctx, renamed)
	require.NoError(t, err)
	require.Equal(t, []string{"acme-desktop"}, result.Target.GatewayClient.ClientInfoNames)

	cleared := chatgptDesktopPayload()
	cleared.GatewayClient = &gen.AiScanTargetGatewayClient{CimdVendorKeys: nil, OauthClientIds: nil, ClientInfoNames: nil}
	result, err = ti.service.UpsertAiScanTarget(ctx, cleared)
	require.NoError(t, err)
	require.Empty(t, result.Target.GatewayClient.ClientInfoNames, "sending the field empty still clears it")
}

func TestDeleteAiScanTargetRefusesIdsTheOrganizationDoesNotOwn(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	_, err := ti.service.DeleteAiScanTarget(ctx, &gen.DeleteAiScanTargetPayload{SessionToken: nil, ID: "codex"})
	requireAiScanErrorCode(t, err, oops.CodeNotFound)
	_, err = ti.service.DeleteAiScanTarget(ctx, &gen.DeleteAiScanTargetPayload{SessionToken: nil, ID: "never-added"})
	requireAiScanErrorCode(t, err, oops.CodeNotFound)
}

func TestUpsertAiScanTargetKeepsAConfigDirAsItWasWritten(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	payload := chatgptDesktopPayload()
	payload.Signatures.ConfigDirs = []string{"~/Library/Application Support/com.openai.chat/", ".claude"}
	result, err := ti.service.UpsertAiScanTarget(ctx, payload)
	require.NoError(t, err)
	require.Equal(t,
		[]string{"~/Library/Application Support/com.openai.chat/", ".claude"},
		result.Target.Signatures.ConfigDirs,
	)
}

func TestUpsertAiScanTargetRejectsWhatAgentsWouldRefuse(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	payload := chatgptDesktopPayload()
	payload.Signatures.Binaries = []string{"../../usr/bin/chatgpt"}
	_, err := ti.service.UpsertAiScanTarget(ctx, payload)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)

	payload = chatgptDesktopPayload()
	payload.Signatures.Binaries = []string{}
	_, err = ti.service.UpsertAiScanTarget(ctx, payload)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)
}

func TestUpsertAiScanTargetRefusesToGrowTheServedSetPastWhatAgentsAccept(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	queries := repo.New(ti.conn)
	var lastFiller string
	for i := len(aitargets.Defaults(aivendors.CompiledSnapshot())); i < aitargets.MaxTargets; i++ {
		filler := aitargets.Target{
			ID:          "filler-" + string(rune('a'+i%26)) + "-" + string(rune('a'+i/26)),
			DisplayName: "Filler",
			Category:    aitargets.CategoryHarness,
			Signatures:  aitargets.Signatures{BundleIDs: []string{}, Binaries: []string{"filler"}, ConfigDirs: []string{}, ProcessNames: []string{}},
			VersionHint: nil,
		}
		_, err := queries.UpsertAIScanTarget(ctx, aitargets.UpsertParams(ti.orgID, filler))
		require.NoError(t, err)
		lastFiller = filler.ID
	}
	require.NotEmpty(t, lastFiller)

	_, err := ti.service.UpsertAiScanTarget(ctx, chatgptDesktopPayload())
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)

	// Simulate an organization that filled the last slot before the new
	// default existed. Polling must keep its targets and defer OpenWhispr.
	legacy := aitargets.ZeroTarget()
	legacy.ID = "legacy-target"
	legacy.DisplayName = "Legacy target"
	legacy.Category = aitargets.CategoryHarness
	legacy.Signatures.Binaries = []string{"legacy"}
	_, err = queries.UpsertAIScanTarget(ctx, aitargets.UpsertParams(ti.orgID, legacy))
	require.NoError(t, err)
	poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	ids := servedTargetIDs(t, aiScanEnvelope(t, poll))
	require.Len(t, ids, aitargets.MaxTargets)
	require.Contains(t, ids, legacy.ID)
	require.NotContains(t, ids, aitargets.OpenWhisprID)

	edit := chatgptDesktopPayload()
	edit.ID = legacy.ID
	edit.DisplayName = "Edited legacy target"
	_, err = ti.service.UpsertAiScanTarget(ctx, edit)
	require.NoError(t, err, "a deferred default must not block editing an existing target")
	_, err = ti.service.DeleteAiScanTarget(ctx, &gen.DeleteAiScanTargetPayload{SessionToken: nil, ID: legacy.ID})
	require.NoError(t, err)
	poll, err = ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	require.Contains(t, servedTargetIDs(t, aiScanEnvelope(t, poll)), aitargets.OpenWhisprID)

	// Leaving the inventory is the only thing that frees a slot: everything
	// in it is served, so deleting one of the organization's own targets is
	// what makes room for another.
	_, err = ti.service.DeleteAiScanTarget(ctx, &gen.DeleteAiScanTargetPayload{SessionToken: nil, ID: lastFiller})
	require.NoError(t, err)
	_, err = ti.service.UpsertAiScanTarget(ctx, chatgptDesktopPayload())
	require.NoError(t, err, "deleting a target frees a slot")
}

func TestExistingCustomOpenWhisprStaysSeparateFromStock(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	payload := chatgptDesktopPayload()
	payload.ID = aitargets.OpenWhisprID
	payload.DisplayName = "OpenWhispr Custom"
	payload.Signatures.Binaries = []string{}
	payload.Signatures.ConfigDirs = []string{"/Applications/CustomDictation.app"}
	_, err := ti.service.UpsertAiScanTarget(ctx, payload)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest, "the stock definition remains read-only")

	// The dashboard previously derived this ID for OpenWhispr Desktop.
	const legacyID = "openwhispr-desktop"
	payload.ID = legacyID
	created, err := ti.service.UpsertAiScanTarget(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, payload.Signatures.ConfigDirs, created.Target.Signatures.ConfigDirs)
	poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	ids := servedTargetIDs(t, aiScanEnvelope(t, poll))
	require.Contains(t, ids, legacyID)
	require.Contains(t, ids, aitargets.OpenWhisprID)

	payload.Signatures.ConfigDirs = []string{"/Applications/UpdatedDictation.app"}
	updated, err := ti.service.UpsertAiScanTarget(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, payload.Signatures.ConfigDirs, updated.Target.Signatures.ConfigDirs)
	_, err = ti.service.DeleteAiScanTarget(ctx, &gen.DeleteAiScanTargetPayload{SessionToken: nil, ID: legacyID})
	require.NoError(t, err)
	list, err := aitargets.LoadOrganizationList(ctx, repo.New(ti.conn), ti.orgID, aivendors.CompiledSnapshot())
	require.NoError(t, err)
	_, known := list.Snapshot.ByID(legacyID)
	require.False(t, known, "historical matches for the deleted ID must not resolve as stock OpenWhispr")
	stock, known := list.Snapshot.ByID(aitargets.OpenWhisprID)
	require.True(t, known)
	require.Equal(t, []string{"/Applications/OpenWhispr.app", "~/Applications/OpenWhispr.app"}, stock.Signatures.ConfigDirs)
	require.Equal(t, []string{"OpenWhispr"}, stock.Signatures.ProcessNames)
	require.Empty(t, stock.Signatures.BundleIDs)
}

func TestEditAIScanTargetCannotDisplaceActiveOpenWhispr(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	catalog := aivendors.CompiledSnapshot()
	queries := repo.New(ti.conn)
	defaults := aitargets.Defaults(catalog)
	size := func(targets []aitargets.Target) int {
		data, err := json.Marshal(aitargets.NewSnapshot(math.MaxInt32, targets).Envelope())
		require.NoError(t, err)
		return len(data)
	}
	// Each appended JSON target adds its one-target size minus the empty
	// envelope size, plus a comma. Trim the final target to fit exactly.
	sizeSoFar, empty := size(defaults), size(nil)
	var last aitargets.Target
	for i := len(defaults); i < aitargets.MaxTargets; i++ {
		filler := aitargets.ZeroTarget()
		// Stored empty signature arrays are encoded as [] rather than null.
		filler.Signatures.BundleIDs = []string{}
		filler.Signatures.Binaries = []string{}
		filler.Signatures.ProcessNames = []string{}
		filler.ID = fmt.Sprintf("byte-filler-%03d", i)
		filler.DisplayName = "Filler"
		filler.Category = aitargets.CategoryHarness
		for j := range aitargets.MaxSignatureEntries {
			filler.Signatures.ConfigDirs = append(filler.Signatures.ConfigDirs, fmt.Sprintf("/padding-%02d-%s", j, strings.Repeat("a", 240)))
		}
		sizeSoFar += size([]aitargets.Target{filler}) - empty + 1
		if excess := sizeSoFar - aitargets.MaxEnvelopeBytes; excess >= 0 {
			for len(filler.Signatures.ConfigDirs) > 1 && excess >= len(filler.Signatures.ConfigDirs[0])+3 {
				excess -= len(filler.Signatures.ConfigDirs[0]) + 3
				filler.Signatures.ConfigDirs = filler.Signatures.ConfigDirs[1:]
			}
			dir := filler.Signatures.ConfigDirs[0]
			if excess >= len(dir)-1 {
				// A whole path plus its JSON punctuation is at most four
				// bytes larger than the removable content.
				excess = len(dir) - 2
				filler.DisplayName = "X"
			}
			filler.Signatures.ConfigDirs[0] = dir[:len(dir)-excess]
			last = filler
		}
		_, err := queries.UpsertAIScanTarget(ctx, aitargets.UpsertParams(ti.orgID, filler))
		require.NoError(t, err)
		if last.ID != "" {
			break
		}
	}
	require.NotEmpty(t, last.ID, "fixture must hit the byte limit before the count limit")
	poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	ids := servedTargetIDs(t, aiScanEnvelope(t, poll))
	require.Less(t, len(ids), aitargets.MaxTargets)
	require.Contains(t, ids, aitargets.OpenWhisprID)

	edit := chatgptDesktopPayload()
	edit.ID = last.ID
	edit.DisplayName = "A longer target name"
	before, err := aitargets.LoadOrganizationList(ctx, queries, ti.orgID, catalog)
	require.NoError(t, err)
	targets := before.Snapshot.Targets()
	require.LessOrEqual(t, size(targets), aitargets.MaxEnvelopeBytes)
	require.Greater(t, size(targets)+len(edit.DisplayName)-len(last.DisplayName), aitargets.MaxEnvelopeBytes)

	edit.Signatures.Binaries = []string{}
	edit.Signatures.ConfigDirs = last.Signatures.ConfigDirs
	_, err = ti.service.UpsertAiScanTarget(ctx, edit)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest)
	poll, err = ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	require.Equal(t, ids, servedTargetIDs(t, aiScanEnvelope(t, poll)))
}

// TestUpsertAiScanTargetRefusesToEditABuiltIn: built-ins are system-supplied
// and read-only. Enforced on the API and not only in the dashboard, because a
// hand-rolled call must not be able to silently redefine what every agent in
// the organization probes for.
func TestUpsertAiScanTargetRefusesToEditABuiltIn(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAgentService(t)

	edited := defaultPayload(t, "cursor")
	edited.Signatures.Binaries = []string{"cursor", "cursor-nightly"}

	_, err := ti.service.UpsertAiScanTarget(ctx, edited)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest, "a built-in's signatures cannot be rewritten")

	// Dropping a built-in's gateway matchers is an edit too: it would quietly
	// make a blocked tool unenforceable. Which built-in carries matchers moves
	// as the registry grows, so ask for one rather than naming a product: a
	// hardcoded id that stopped carrying matchers would leave this asserting
	// nothing.
	withMatchers, found := firstDefaultWithGatewayMatchers()
	require.True(t, found, "the case only bites for a built-in that has matchers")
	unlinked := defaultPayload(t, withMatchers.ID)
	unlinked.GatewayClient = &gen.AiScanTargetGatewayClient{
		CimdVendorKeys:  []string{},
		OauthClientIds:  []string{},
		ClientInfoNames: []string{},
	}
	_, err = ti.service.UpsertAiScanTarget(ctx, unlinked)
	requireAiScanErrorCode(t, err, oops.CodeBadRequest, "a built-in's gateway matchers cannot be dropped")

	// Presenting the built-in unchanged is refused too, and that is the point
	// of the rule rather than an edge of it. There is nothing left to write
	// about a built-in: its definition is compiled in and every organization
	// is served it. Accepting the write would record a row carrying nothing,
	// mark the built-in customized and log an update that changed nothing.
	_, err = ti.service.UpsertAiScanTarget(ctx, defaultPayload(t, "cursor"))
	requireAiScanErrorCode(t, err, oops.CodeBadRequest, "there is nothing to write about a built-in")
}

func TestAiScanTargetEndpointsRequireOrganizationAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgRead, ti.orgID))

	_, err := ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{SessionToken: nil})
	requireAiScanErrorCode(t, err, oops.CodeForbidden)
	_, err = ti.service.UpsertAiScanTarget(ctx, chatgptDesktopPayload())
	requireAiScanErrorCode(t, err, oops.CodeForbidden)
	_, err = ti.service.DeleteAiScanTarget(ctx, &gen.DeleteAiScanTargetPayload{SessionToken: nil, ID: "aider"})
	requireAiScanErrorCode(t, err, oops.CodeForbidden)
}

func TestUpdateConfigurationRejectsAIScanKey(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
	ctx = withPlatformAdmin(t, ctx)

	_, err := ti.service.UpdateConfiguration(ctx, &gen.UpdateConfigurationPayload{
		Config: map[string]any{"ai_scan": map[string]any{"targets": []any{}}},
	})
	requireAiScanErrorCode(t, err, oops.CodeInvalid)
}

func TestStoredAIScanKeyIsNeverServedAndDoesNotShapeTheEtag(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	queries := repo.New(ti.conn)
	_, err := queries.UpsertDeviceAgentConfiguration(ctx, repo.UpsertDeviceAgentConfigurationParams{
		OrganizationID: ti.orgID,
		SchemaVersion:  1,
		Config:         []byte(`{"ai_scan":{"legacy":true},"ai_scan_interval_seconds":21600}`),
	})
	require.NoError(t, err)

	stored, err := ti.service.GetConfiguration(ctx, &gen.GetConfigurationPayload{})
	require.NoError(t, err)
	require.NotContains(t, stored.Config, "ai_scan")
	require.EqualValues(t, 21600, stored.Config["ai_scan_interval_seconds"])

	poll, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new("developer@example.com")})
	require.NoError(t, err)
	envelope := aiScanEnvelope(t, poll)
	require.NotContains(t, envelope, "legacy")
	require.Contains(t, envelope, "targets")

	_, err = queries.UpsertDeviceAgentConfiguration(ctx, repo.UpsertDeviceAgentConfigurationParams{
		OrganizationID: ti.orgID,
		SchemaVersion:  1,
		Config:         []byte(`{"ai_scan_interval_seconds":21600}`),
	})
	require.NoError(t, err)
	clean, err := ti.service.GetConfiguration(ctx, &gen.GetConfigurationPayload{})
	require.NoError(t, err)
	require.Equal(t, clean.Etag, stored.Etag, "the etag must hash the served document, not the stored one")
}

// TestUpsertAiScanTargetClearsTheDecisionWhenEnforceabilityIsLost: the upsert
// replaces the definition and never touches status, so an edit that clears a
// target's last gateway matcher would leave a block recorded that nothing can
// enforce, and adding a matcher back later would revive it with nobody having
// decided again. Losing enforceability clears the decision instead, and that
// clearing is logged as the decision change it is.
func TestUpsertAiScanTargetClearsTheDecisionWhenEnforceabilityIsLost(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	linked := chatgptDesktopPayload()
	linked.GatewayClient = &gen.AiScanTargetGatewayClient{
		CimdVendorKeys:  []string{},
		OauthClientIds:  []string{"https://client.example/desktop/client.json"},
		ClientInfoNames: []string{},
	}
	_, err := ti.service.UpsertAiScanTarget(ctx, linked)
	require.NoError(t, err)

	// Block it the way the decision endpoint does.
	_, err = repo.New(ti.conn).SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
		OrganizationID: ti.orgID,
		ID:             linked.ID,
		Status:         "blocked",
		Rationale:      conv.ToPGTextEmpty("not approved"),
	})
	require.NoError(t, err)
	decisions, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAIToolDecisionSet)
	require.NoError(t, err)

	statusOf := func() string {
		rows, err := repo.New(ti.conn).ListAIScanTargets(ctx, ti.orgID)
		require.NoError(t, err)
		for _, row := range rows {
			if row.ID == linked.ID {
				return row.Status
			}
		}
		require.FailNow(t, "target row missing")
		return ""
	}
	require.Equal(t, "blocked", statusOf())

	// The edit that removes the last matcher.
	unlinked := chatgptDesktopPayload()
	unlinked.GatewayClient = &gen.AiScanTargetGatewayClient{CimdVendorKeys: []string{}, OauthClientIds: []string{}, ClientInfoNames: []string{}}
	_, err = ti.service.UpsertAiScanTarget(ctx, unlinked)
	require.NoError(t, err)
	require.Equal(t, "unreviewed", statusOf(), "a block nothing can enforce must not outlive the edit that made it unenforceable")

	decisionsAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAIToolDecisionSet)
	require.NoError(t, err)
	require.Equal(t, decisions+1, decisionsAfter, "clearing the decision is a decision change and is logged as one")

	// Restoring the matcher does not restore the block: the organization
	// decides again once the target can be recognized at the gateway.
	_, err = ti.service.UpsertAiScanTarget(ctx, linked)
	require.NoError(t, err)
	require.Equal(t, "unreviewed", statusOf(), "re-adding a matcher must not silently reactivate the old block")
}

// TestListAiScanTargetsCarriesEachTargetsAccessDecision: the list reports the
// same verdict the detections carry, for every target in the library whether
// or not the device agent has seen it: a recorded decision on a built-in with
// a gateway matcher is in force, an untouched built-in is unreviewed, and a
// target without a matcher is never enforceable.
func TestListAiScanTargetsCarriesEachTargetsAccessDecision(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	var decided, untouched, inert *aitargets.Target
	for _, target := range aitargets.Defaults(aivendors.CompiledSnapshot()) {
		switch {
		case aitargets.Enforceable(target) && decided == nil:
			decided = &target
		case aitargets.Enforceable(target) && untouched == nil:
			untouched = &target
		case !aitargets.Enforceable(target) && inert == nil:
			inert = &target
		}
	}
	require.NotNil(t, decided, "the catalog ships a built-in with a gateway matcher")
	require.NotNil(t, untouched, "the catalog ships a second built-in with a gateway matcher")
	require.NotNil(t, inert, "the catalog ships a built-in without a gateway matcher")

	// Block one the way the decision endpoint does.
	_, err := repo.New(ti.conn).SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
		OrganizationID: ti.orgID,
		ID:             decided.ID,
		Status:         "blocked",
		Rationale:      conv.ToPGTextEmpty("not approved"),
	})
	require.NoError(t, err)

	listed, err := ti.service.ListAiScanTargets(ctx, &gen.ListAiScanTargetsPayload{SessionToken: nil})
	require.NoError(t, err)
	byID := make(map[string]*gen.AiScanTarget, len(listed.Targets))
	for _, target := range listed.Targets {
		require.NotNil(t, target.Access, "every target carries its access summary: %s", target.ID)
		byID[target.ID] = target
	}

	require.Equal(t, "blocked", byID[decided.ID].Access.State)
	require.Equal(t, "blocked", byID[decided.ID].Access.Decision)
	require.True(t, byID[decided.ID].Access.Enforceable)
	require.Equal(t, "not approved", conv.PtrValOr(byID[decided.ID].Access.Rationale, ""))

	require.Equal(t, "unreviewed", byID[untouched.ID].Access.State)
	require.Equal(t, "unreviewed", byID[untouched.ID].Access.Decision)
	require.True(t, byID[untouched.ID].Access.Enforceable, "a built-in with a matcher can be decided about")
	require.Nil(t, byID[untouched.ID].Access.Rationale)

	require.Equal(t, "unreviewed", byID[inert.ID].Access.State)
	require.False(t, byID[inert.ID].Access.Enforceable, "no matcher, nothing to enforce")
}

func builtinListVersion() int32 {
	return aitargets.ListVersion(aitargets.Defaults(aivendors.CompiledSnapshot()))
}

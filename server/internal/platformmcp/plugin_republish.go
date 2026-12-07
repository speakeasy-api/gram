package platformmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/dashboardlinks"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	plugindelivery "github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

const operationRepublishPlugin = "republish_plugin"

// Republish outcomes.
const (
	// PluginRepublishEnqueued means a publish of the project's packages was
	// requested. It has not necessarily landed yet.
	PluginRepublishEnqueued = "enqueued"
	// PluginRepublishAlreadyCurrent means the plugin's stored package inputs
	// already matched, so nothing was requested.
	PluginRepublishAlreadyCurrent = "already_current"
)

// pluginRepublishNote is returned with an enqueued result so an agent reports
// the asynchronous publish honestly.
const pluginRepublishNote = "Publishing runs in the background, so a requested publish is not yet a published package. Call get_plugin again later: publication_evidence.fresh=true confirms the package caught up. Installed clients are not inspected."

// pluginRepublishSignalSkippedNote is returned for a retry of an enqueued
// republish that did not signal the publish again, because the retry
// allowance is spent or could not be checked.
const pluginRepublishSignalSkippedNote = "This repeats a republish that was already requested. The publish was not signalled again because the retry allowance is spent or could not be checked; the original request still stands. Call get_plugin again later: publication_evidence.fresh=true confirms the package caught up. Installed clients are not inspected."

// pluginAlreadyCurrentNote is returned when nothing was requested.
const pluginAlreadyCurrentNote = "The plugin's published package already matches its current inputs, and no plugin whose auto sync is off has changes waiting, so no publish was requested. Installed clients are not inspected."

var (
	ErrPluginRepublishInvalid                  = errors.New("invalid platform mcp plugin republish")
	ErrPluginRepublishUnavailable              = errors.New("platform mcp plugin republish unavailable")
	ErrPluginRepublishNotConfigured            = errors.New("platform mcp plugin publishing not configured")
	ErrPluginRepublishConflict                 = errors.New("platform mcp plugin republish conflict")
	ErrPluginRepublishBindingMigrationRequired = errors.New("platform mcp plugin repository binding migration required")
)

// PluginRepublishError is a bounded refusal from republish_plugin.
type PluginRepublishError struct {
	// Code is the stable refusal code returned to the caller.
	Code string

	// Message tells the agent what happened and what to do next.
	Message string

	// DashboardURL is where the administrator can finish the job, when known.
	DashboardURL string

	// Cause is the sentinel or internal error behind the refusal.
	Cause error
}

func (e *PluginRepublishError) Error() string { return e.Message }
func (e *PluginRepublishError) Unwrap() error { return e.Cause }

type RepublishPluginInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID      string `json:"-"`
	Plugin         string `json:"plugin" jsonschema:"exact plugin ID, slug, or name returned by list_plugins"`
	Confirmed      bool   `json:"confirmed" jsonschema:"set true only after the user explicitly confirms republishing every plugin in this project, including changes waiting on plugins whose auto sync is off"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-generated idempotency key, at most 128 characters; reuse only to retry this exact request"`
}

// RepublishedPlugin echoes the plugin the request resolved to.
type RepublishedPlugin struct {
	// ID is the resolved plugin ID.
	ID string `json:"id"`

	// Name is the administrator-facing plugin name.
	Name string `json:"name"`

	// Slug is the plugin's project-unique slug.
	Slug string `json:"slug"`

	// IsDefault marks the project's fallback plugin.
	IsDefault bool `json:"is_default"`
}

type RepublishPluginOutput struct {
	// ProjectID echoes the project whose packages were republished.
	ProjectID string `json:"project_id"`

	// Plugin is the plugin the request named.
	Plugin RepublishedPlugin `json:"plugin"`

	// Outcome is "enqueued" or "already_current".
	Outcome string `json:"outcome"`

	// PublicationEvidence is read after the request committed. Right after an
	// enqueue it normally still reports fresh=false.
	PublicationEvidence *PluginPublicationEvidence `json:"publication_evidence"`

	// Note states whether a publish was requested and that it is asynchronous.
	Note string `json:"note"`

	// Receipt identifies the idempotent request.
	Receipt RiskMutationToolReceipt `json:"receipt"`
}

// pluginRepublishReceipt is the replayable result stored with the receipt.
type pluginRepublishReceipt struct {
	Plugin      RepublishedPlugin `json:"plugin"`
	Outcome     string            `json:"outcome"`
	Publication string            `json:"publication_request"`
}

type normalizedRepublishPlugin struct {
	ProjectID string `json:"project_id"`
	PluginID  string `json:"plugin_id"`
}

// WithRepublish enables republish_plugin. Publication requests are the durable
// outbox path; the signaler is the debounced fallback used when emission is
// disabled. Either one is enough to request a publish.
func (s *PluginsService) WithRepublish(publication plugindelivery.PublicationRequests, publisher plugindelivery.PluginSyncSignaler, budget OperationBudget) *PluginsService {
	if s != nil {
		s.publication = publication
		s.publisher = publisher
		s.republishBudget = budget
	}
	return s
}

func (s *PluginsService) republishValid() bool {
	return s.valid() && s.publicationEvidence != nil && s.republishBudget.valid() && (s.publication.Enabled || s.publisher != nil)
}

// RepublishPlugin requests a manual sync of the project's plugin packages when
// the named plugin's package is stale, or when a plugin whose auto sync is off
// has changes waiting. The request goes through the same fingerprint-gated,
// per-project publish the rollout sweep uses, so it regenerates every plugin in
// the project and a package whose inputs did not change is left as it is. Like
// the dashboard's Sync changes, it also publishes the pending changes of
// plugins whose auto sync is off.
func (s *PluginsService) RepublishPlugin(ctx context.Context, principal Principal, input RepublishPluginInput) (RepublishPluginOutput, error) {
	if !s.republishValid() {
		return RepublishPluginOutput{}, pluginRepublishUnavailable(nil)
	}
	if !input.Confirmed {
		return RepublishPluginOutput{}, &PluginRepublishError{
			Code:         "confirmation_required",
			Message:      "Tell the user that this republishes every plugin in the project, not only the one named, including any changes waiting on plugins whose auto sync is off, ask them to explicitly confirm it, then call this tool again with the same inputs and idempotency_key, changing only confirmed to true.",
			DashboardURL: "",
			Cause:        ErrPluginRepublishInvalid,
		}
	}
	input.ProjectID = strings.TrimSpace(input.ProjectID)
	input.IdempotencyKey = strings.TrimSpace(input.IdempotencyKey)
	if principal.UserID == "" || input.IdempotencyKey == "" || len(input.IdempotencyKey) > 128 {
		return RepublishPluginOutput{}, pluginRepublishInvalid("Supply an idempotency key of at most 128 characters.")
	}
	q := platformrepo.New(s.db)
	project, err := s.resolveProject(ctx, q, principal, input.ProjectID)
	if err != nil {
		return RepublishPluginOutput{}, err
	}
	target, err := s.resolve(ctx, q, principal, project.ID, input.Plugin)
	if err != nil {
		return RepublishPluginOutput{}, err
	}
	// A legacy connection cannot publish until staff verifies and binds its
	// repository. An existing receipt can still answer without side effects.
	destination, err := pluginsrepo.New(s.db).GetPluginPublishDestination(ctx, project.ID)
	migrationRequired := err == nil && !destination.Bound
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RepublishPluginOutput{}, pluginRepublishUnavailable(fmt.Errorf("check plugin repository binding: %w", err))
	}
	payload, err := json.Marshal(normalizedRepublishPlugin{ProjectID: project.ID.String(), PluginID: target.ID.String()})
	if err != nil {
		return RepublishPluginOutput{}, pluginRepublishInvalid("The republish request could not be normalized.")
	}
	digest := sha256.Sum256(append([]byte("platform-mcp-plugin-republish-v1\x00"), payload...))
	plugin := RepublishedPlugin{ID: target.ID.String(), Name: target.Name, Slug: target.Slug, IsDefault: target.IsDefault}

	// Charged after the target is resolved, so a refused call does not spend
	// the allowance, and only when no completed receipt answers the request;
	// see executeChargedMutationReceipt.
	charge := func(ctx context.Context) error {
		return s.republishBudget.AllowConnectionOrOrganization(ctx, principal)
	}
	chargeNew := func(ctx context.Context) error {
		if migrationRequired {
			return &PluginRepublishError{
				Code:         "binding_migration_required",
				Message:      "This project's existing plugin repository has no verified binding. Ask Speakeasy staff to migrate the repository binding, then retry after they confirm the migration. Nothing was requested.",
				DashboardURL: "",
				Cause:        ErrPluginRepublishBindingMigrationRequired,
			}
		}
		return charge(ctx)
	}
	receipt, err := executeChargedMutationReceipt(ctx, chargeNew, mutationReceiptExecution[pluginRepublishReceipt]{
		DB: s.db, Now: s.now, Principal: principal, Project: project, Operation: operationRepublishPlugin,
		IdempotencyKey: input.IdempotencyKey, InputHash: hex.EncodeToString(digest[:]), Label: "plugin republish",
		Invalid: func(error) error { return pluginRepublishInvalid("The republish request is invalid.") },
		Conflict: func(message string) error {
			return &PluginRepublishError{Code: "conflict", Message: message, DashboardURL: "", Cause: ErrPluginRepublishConflict}
		},
		Unavailable: pluginRepublishUnavailable,
		ValidateReplay: func(stored []byte) bool {
			var result pluginRepublishReceipt
			return json.Unmarshal(stored, &result) == nil && (result.Outcome == PluginRepublishEnqueued || result.Outcome == PluginRepublishAlreadyCurrent)
		},
		EncodeResult: func(result pluginRepublishReceipt) ([]byte, error) {
			encoded, err := json.Marshal(result)
			if err != nil {
				return nil, fmt.Errorf("encode plugin republish receipt: %w", err)
			}
			return encoded, nil
		},
		Mutate: func(ctx context.Context, tx pgx.Tx) (pluginRepublishReceipt, error) {
			// Read inside the receipt transaction so a retry of a request that
			// already committed replays its stored outcome instead of
			// re-deciding from evidence that the publish itself has since moved.
			paused, err := pluginsrepo.New(tx).ListAutoSyncPausedPluginSlugs(ctx, project.ID)
			if err != nil {
				return pluginRepublishReceipt{}, fmt.Errorf("list plugins with auto sync off: %w", err)
			}
			// Only a manual sync publishes the pending changes of plugins whose
			// auto sync is off, so the republish is not skipped while one of
			// them is stale, even when the named plugin is current.
			otherPaused := slices.DeleteFunc(slices.Clone(paused), func(slug string) bool { return slug == target.Slug })
			evidence, pausedFresh := s.readPublicationEvidenceWithOthers(ctx, principal, project.ID, target.Slug, otherPaused)
			if evidence.NotConfigured {
				return pluginRepublishReceipt{}, s.pluginRepublishNotConfigured(ctx, principal, project)
			}
			if evidence.Fresh != nil && *evidence.Fresh && pausedFresh {
				return pluginRepublishReceipt{Plugin: plugin, Outcome: PluginRepublishAlreadyCurrent, Publication: ""}, nil
			}
			// Unknown or unavailable evidence still requests a publish: the
			// publish is fingerprint-gated, so an unnecessary request is a no-op.
			outcome, err := s.publication.SyncProjectWithOutcome(ctx, tx, principal.OrganizationID, project.ID, principal.UserID)
			if err != nil {
				return pluginRepublishReceipt{}, fmt.Errorf("request plugin republish: %w", err)
			}
			if outcome == plugindelivery.ProjectPublicationNotConfigured {
				return pluginRepublishReceipt{}, s.pluginRepublishNotConfigured(ctx, principal, project)
			}
			if outcome == plugindelivery.ProjectPublicationEmissionDisabled && s.publisher == nil {
				return pluginRepublishReceipt{}, pluginRepublishUnavailable(errors.New("no publish path is composed"))
			}
			return pluginRepublishReceipt{Plugin: plugin, Outcome: PluginRepublishEnqueued, Publication: string(outcome)}, nil
		},
	})
	if err != nil {
		return RepublishPluginOutput{}, err
	}
	var stored pluginRepublishReceipt
	if err := json.Unmarshal(receipt.ResultPayload, &stored); err != nil {
		return RepublishPluginOutput{}, pluginRepublishUnavailable(err)
	}
	// A durable outbox request already covers the publish. Otherwise signal
	// the debounced publish now that the receipt committed; a replay signals
	// again, which the debounce collapses, so a retry after a failed signal
	// recovers. That repeat signal is charged (see chargeRerun); when the charge
	// fails the stored result still answers, with a note that the publish was
	// not signalled again.
	note := pluginRepublishNote
	if stored.Outcome == PluginRepublishAlreadyCurrent {
		note = pluginAlreadyCurrentNote
	}
	if stored.Outcome == PluginRepublishEnqueued && stored.Publication != string(plugindelivery.ProjectPublicationEnqueued) {
		if migrationRequired {
			note = "This repeats a republish that was already requested. The publish was not signalled again because the repository binding needs migration. Ask Speakeasy staff to migrate the repository binding."
		} else if err := chargeRerun(ctx, receipt, charge); err != nil {
			skippedRerun(ctx, s.metadataLogger, err)
			note = pluginRepublishSignalSkippedNote
		} else if s.publisher != nil {
			if err := s.publisher.SignalPluginSync(context.WithoutCancel(ctx), project.ID, principal.UserID); err != nil {
				return RepublishPluginOutput{}, pluginRepublishUnavailable(fmt.Errorf("signal plugin sync: %w", err))
			}
		}
	}
	return RepublishPluginOutput{
		ProjectID:           project.ID.String(),
		Plugin:              stored.Plugin,
		Outcome:             stored.Outcome,
		PublicationEvidence: s.readPublicationEvidence(ctx, principal, project.ID, stored.Plugin.Slug),
		Note:                note,
		Receipt:             riskMutationToolReceipt(receipt),
	}, nil
}

func (s *PluginsService) pluginRepublishNotConfigured(ctx context.Context, principal Principal, project ResolvedProject) error {
	refusal := &PluginRepublishError{
		Code:         "not_configured",
		Message:      "This project has no package repository connected, so none of its plugins can be published. Connect one from the project's Plugins page in the AICP dashboard; nothing was requested.",
		DashboardURL: "",
		Cause:        ErrPluginRepublishNotConfigured,
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if s.dashboardURL != nil && ok && authCtx != nil && authCtx.ActiveOrganizationID == principal.OrganizationID && strings.TrimSpace(authCtx.OrganizationSlug) != "" {
		refusal.DashboardURL = dashboardlinks.Plugins(authCtx.OrganizationSlug, project.Slug).URL(requestDashboardURL(ctx, s.dashboardURL, s.serverURL))
	}
	return refusal
}

func pluginRepublishInvalid(message string) error {
	return &PluginRepublishError{Code: "invalid_request", Message: message, DashboardURL: "", Cause: ErrPluginRepublishInvalid}
}

func pluginRepublishUnavailable(cause error) error {
	return &PluginRepublishError{
		Code:         unavailableCode,
		Message:      "A publish could not be requested from here right now. Nothing was published; try again shortly, or publish from the project's Plugins page in the AICP dashboard.",
		DashboardURL: "",
		Cause:        errors.Join(ErrPluginRepublishUnavailable, cause),
	}
}

package environments

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
)

// systemEntryLister reads one environment's entries in name order.
// LoadSystemEnv passes one that decrypts secrets; the names-only reader passes
// one that leaves them sealed.
type systemEntryLister func(ctx context.Context, projectID uuid.UUID, environmentID uuid.UUID) ([]repo.EnvironmentEntry, error)

// resolveSystemEntries returns the stored entries a tool call or resource read
// through toolsetID loads for one source. It merges three layers, each
// replacing entries of the same name from the layer before it, ignoring case:
// the source's environment, then the toolset's linked environment, then the
// system-provided variables of the MCP-attached environment. Within a layer
// the entries are taken in name order, so two names that differ only by case
// always resolve the same way.
//
// toolsetLayers.merge is the only place that decides which entry wins.
// LoadSystemEnv builds the environment a call runs with from it, and
// LoadSystemEnvEntryNames reports the same entries without their values, so a
// policy check and the call it guards cannot disagree.
func resolveSystemEntries(
	ctx context.Context,
	envRepo *repo.Queries,
	metadataRepo *mcpmetadata_repo.Queries,
	list systemEntryLister,
	projectID uuid.UUID,
	toolsetID uuid.UUID,
	sourceKind string,
	sourceSlug string,
) ([]repo.EnvironmentEntry, error) {
	sourceEntries, err := sourceLayer(ctx, envRepo, list, projectID, sourceKind, sourceSlug)
	if err != nil {
		return nil, fmt.Errorf("load source environment: %w", err)
	}
	layers, err := loadToolsetLayers(ctx, envRepo, metadataRepo, list, projectID, toolsetID)
	if err != nil {
		return nil, err
	}
	return layers.merge(sourceEntries), nil
}

// toolsetLayers holds what every source behind one toolset shares: the
// entries of the toolset's linked environment, the system-provided entries of
// the MCP-attached environment, and the server's variable settings. Loading
// them once serves every source of the toolset.
type toolsetLayers struct {
	toolset   []repo.EnvironmentEntry
	attached  []repo.EnvironmentEntry
	variables serverVariables
}

func loadToolsetLayers(
	ctx context.Context,
	envRepo *repo.Queries,
	metadataRepo *mcpmetadata_repo.Queries,
	list systemEntryLister,
	projectID uuid.UUID,
	toolsetID uuid.UUID,
) (toolsetLayers, error) {
	var layers toolsetLayers

	toolsetEntries, _, err := toolsetLayer(ctx, envRepo, list, projectID, toolsetID)
	if err != nil {
		return layers, fmt.Errorf("load toolset environment: %w", err)
	}
	attachedEntries, variables, err := attachedLayer(ctx, metadataRepo, list, projectID, toolsetID)
	if err != nil {
		return layers, fmt.Errorf("load attached environment: %w", err)
	}

	layers.toolset = toolsetEntries
	layers.attached = attachedEntries
	layers.variables = variables
	return layers, nil
}

// merge lays the toolset's layers over one source's entries. A later layer
// replaces an entry of the same name, ignoring case.
func (l toolsetLayers) merge(sourceEntries []repo.EnvironmentEntry) []repo.EnvironmentEntry {
	merged := make([]repo.EnvironmentEntry, 0, len(sourceEntries)+len(l.toolset)+len(l.attached))
	position := make(map[string]int, cap(merged))
	for _, layer := range [][]repo.EnvironmentEntry{sourceEntries, l.toolset, l.attached} {
		for _, entry := range layer {
			key := strings.ToLower(entry.Name)
			if at, ok := position[key]; ok {
				merged[at] = entry
				continue
			}
			position[key] = len(merged)
			merged = append(merged, entry)
		}
	}
	return merged
}

// serverVariables is how the MCP server over a toolset sources its variables.
type serverVariables struct {
	// complete says the settings list every variable the server sources. A
	// call then drops every stored value they do not mark as provided by the
	// system. False for a server set up before these settings: its calls
	// send every stored value they load.
	complete bool

	// providedBy maps a lowercased variable name to who provides it:
	// "system", "user" or "none".
	providedBy map[string]string
}

// sends reports whether a call sends the stored value of the named variable.
// It is the rule tool calls and resource reads apply to their system
// environment before they run (filterOmittedEnvVars in the mcp package).
func (v serverVariables) sends(name string) bool {
	return !v.complete || v.providedBy[strings.ToLower(name)] == "system"
}

// sourceLayer reads the entries of the environment linked to a tool or
// resource source. A source with no linked environment has none.
func sourceLayer(ctx context.Context, envRepo *repo.Queries, list systemEntryLister, projectID uuid.UUID, sourceKind string, sourceSlug string) ([]repo.EnvironmentEntry, error) {
	sourceEnv, err := envRepo.GetEnvironmentForSource(ctx, repo.GetEnvironmentForSourceParams{
		SourceKind: sourceKind,
		SourceSlug: sourceSlug,
		ProjectID:  projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("get environment for source: %w", err)
	}

	entries, err := list(ctx, projectID, sourceEnv.ID)
	if err != nil {
		return nil, fmt.Errorf("list environment entries: %w", err)
	}
	return entries, nil
}

// toolsetLayer reads the entries of the environment linked to the toolset.
// linked is false when the toolset has no linked environment.
func toolsetLayer(ctx context.Context, envRepo *repo.Queries, list systemEntryLister, projectID uuid.UUID, toolsetID uuid.UUID) (entries []repo.EnvironmentEntry, linked bool, err error) {
	toolsetEnv, err := envRepo.GetEnvironmentForToolset(ctx, repo.GetEnvironmentForToolsetParams{
		ToolsetID: toolsetID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("get environment for toolset: %w", err)
	}

	entries, err = list(ctx, projectID, toolsetEnv.ID)
	if err != nil {
		return nil, false, fmt.Errorf("list environment entries: %w", err)
	}
	return entries, true, nil
}

// attachedLayer reads the entries the MCP server takes from its attached
// environment: only the variables it marks as provided by the system, read
// from its default environment. It also returns the server's variable
// settings, which it reads on the way.
func attachedLayer(ctx context.Context, metadataRepo *mcpmetadata_repo.Queries, list systemEntryLister, projectID uuid.UUID, toolsetID uuid.UUID) ([]repo.EnvironmentEntry, serverVariables, error) {
	variables := serverVariables{complete: false, providedBy: map[string]string{}}

	metadata, err := metadataRepo.GetMetadataByBackendID(ctx, mcpmetadata_repo.GetMetadataByBackendIDParams{ProjectID: projectID, BackendID: toolsetID, ToolsetBackend: true})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, variables, nil
	case err != nil:
		return nil, variables, fmt.Errorf("get metadata for toolset: %w", err)
	}

	// The variables configured for this MCP server.
	configs, err := metadataRepo.ListEnvironmentConfigs(ctx, metadata.ID)
	if err != nil {
		return nil, variables, fmt.Errorf("list mcp environment configs: %w", err)
	}
	variables.complete = metadata.DefaultEnvironmentID.Valid
	for _, config := range configs {
		variables.providedBy[strings.ToLower(config.VariableName)] = config.ProvidedBy
	}
	if !metadata.DefaultEnvironmentID.Valid || len(configs) == 0 {
		return nil, variables, nil
	}

	all, err := list(ctx, projectID, metadata.DefaultEnvironmentID.UUID)
	if err != nil {
		return nil, variables, fmt.Errorf("list environment entries: %w", err)
	}

	include := make(map[string]bool, len(configs))
	for _, config := range configs {
		if config.ProvidedBy == "system" {
			include[config.VariableName] = true
		}
	}
	entries := make([]repo.EnvironmentEntry, 0, len(include))
	for _, entry := range all {
		if include[entry.Name] {
			entries = append(entries, entry)
		}
	}
	return entries, variables, nil
}

// entryValues maps each entry's name to its value.
func entryValues(entries []repo.EnvironmentEntry) map[string]string {
	values := make(map[string]string, len(entries))
	for _, entry := range entries {
		values[entry.Name] = entry.Value
	}
	return values
}

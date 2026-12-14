package environments

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
)

// SystemEntryName describes one stored entry that LoadSystemEnv would merge
// into a tool call. It never carries the entry's value.
type SystemEntryName struct {
	// Name is the environment variable name.
	Name string

	// IsSecret reports whether the entry is stored as a secret.
	IsSecret bool

	// HasValue reports whether the stored value is non-empty.
	HasValue bool

	// Sent reports whether a call sends the entry. It is false when the
	// server's variable settings make the call drop it: they list every
	// variable the server sources and do not mark this one as provided by
	// the system.
	Sent bool
}

// SystemSource names a tool or resource source, as LoadSystemEnv takes it.
type SystemSource struct {
	Kind string
	Slug string
}

// LoadSystemEnvEntryNames is the names-only sibling of LoadSystemEnv. For each
// source, in the order given, it reports the entries LoadSystemEnv would load
// for a call through toolsetID from that source, decided by the same merge.
// Pass the zero SystemSource for the toolset layers alone. The toolset's own
// layers are read once, however many sources there are.
//
// It never decrypts a value and never returns one, so it is safe to use for
// policy checks made before a call exists and for listings shown to
// administrators. A check that guards a call in progress reads
// StoredSecretNames from the environment the call is about to run with
// instead, so it judges exactly what the call uses.
func LoadSystemEnvEntryNames(ctx context.Context, db repo.DBTX, projectID uuid.UUID, toolsetID uuid.UUID, sources []SystemSource) ([][]SystemEntryName, error) {
	envRepo := repo.New(db)
	sealed := func(ctx context.Context, projectID uuid.UUID, environmentID uuid.UUID) ([]repo.EnvironmentEntry, error) {
		rows, err := envRepo.ListEnvironmentEntries(ctx, repo.ListEnvironmentEntriesParams{
			ProjectID:     projectID,
			EnvironmentID: environmentID,
		})
		if err != nil {
			return nil, fmt.Errorf("query error: %w", err)
		}
		return rows, nil
	}

	layers, err := loadToolsetLayers(ctx, envRepo, mcpmetadata_repo.New(db), sealed, projectID, toolsetID)
	if err != nil {
		return nil, err
	}

	bySource := make([][]SystemEntryName, 0, len(sources))
	for _, source := range sources {
		sourceEntries, err := sourceLayer(ctx, envRepo, sealed, projectID, source.Kind, source.Slug)
		if err != nil {
			return nil, fmt.Errorf("load source environment: %w", err)
		}
		entries := layers.merge(sourceEntries)

		names := make([]SystemEntryName, 0, len(entries))
		for _, entry := range entries {
			hasValue := entry.Value != ""
			if entry.IsSecret {
				// Empty secrets are stored as an encrypted empty string, so
				// emptiness comes from the ciphertext length. A value that cannot
				// be read counts as present, so a check never misses a secret.
				empty, err := encryption.IsEmptyCiphertext(entry.Value)
				hasValue = err != nil || !empty
			}
			names = append(names, SystemEntryName{
				Name:     entry.Name,
				IsSecret: entry.IsSecret,
				HasValue: hasValue,
				Sent:     layers.variables.sends(entry.Name),
			})
		}
		bySource = append(bySource, names)
	}
	return bySource, nil
}

// StoredSecretNames returns the names of the stored secrets a call sends:
// entries stored as a secret, with a value, that the server's variable
// settings do not drop. An empty secret carries nothing to leak, so it is left
// out.
func StoredSecretNames(entries []SystemEntryName) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsSecret && entry.HasValue && entry.Sent {
			names = append(names, entry.Name)
		}
	}
	return names
}

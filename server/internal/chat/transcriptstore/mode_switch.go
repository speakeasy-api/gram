package transcriptstore

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/moderepo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
)

// A project only moves forward, from plaintext to shadow mode, where every
// write also seals a transcript. The switch takes the caller's transaction, so
// the caller can record who made it in the same one.

// ProjectTranscripts is how far one project is with its transcripts.
type ProjectTranscripts struct {
	ProjectID uuid.UUID
	Name      string
	Slug      string
	Mode      Mode

	// ModeChangedAt is zero in plaintext mode.
	ModeChangedAt time.Time

	// Messages is how many messages the project holds, and Transcripts how
	// many of them have a current transcript.
	Completion
}

// ListProjectTranscripts returns the organization's projects by name. It reads
// no body, but it visits an index entry per message.
func ListProjectTranscripts(ctx context.Context, db DBTX, organizationID string) ([]ProjectTranscripts, error) {
	rows, err := moderepo.New(db).ListProjects(ctx, organizationID)
	if err != nil {
		return nil, safe(err)
	}
	projects := make([]ProjectTranscripts, 0, len(rows))
	for _, row := range rows {
		mode := ModePlaintext
		if row.Mode != "" {
			mode, err = parseMode(row.Mode)
		}
		if err != nil {
			return nil, err
		}
		projects = append(projects, ProjectTranscripts{
			ProjectID:     row.ID,
			Name:          row.Name,
			Slug:          row.Slug,
			Mode:          mode,
			ModeChangedAt: row.ModeChangedAt.Time,
			Completion:    Completion{Messages: row.Messages, Transcripts: row.Transcripts},
		})
	}
	return projects, nil
}

// SwitchToShadow moves the organization's project from plaintext to shadow
// mode, and reports whether it did: a project already past plaintext mode stays
// as it is. The organization must have a transcript key first, or the project's
// next write has to make one.
func SwitchToShadow(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID) (bool, error) {
	owned, err := repo.New(db).OwnsProject(ctx, repo.OwnsProjectParams{ProjectID: projectID, OrganizationID: organizationID})
	if err != nil {
		return false, safe(err)
	}
	if !owned {
		return false, ErrNotOwned
	}
	switched, err := moderepo.New(db).InsertShadow(ctx, moderepo.InsertShadowParams{ProjectID: projectID, OrganizationID: organizationID})
	if err != nil {
		return false, safe(err)
	}
	return switched > 0, nil
}

// HasUnsealedMessages reports whether any message of the project lacks a current
// transcript, so encrypted mode could not serve it.
func HasUnsealedMessages(ctx context.Context, db repo.DBTX, projectID uuid.UUID) (bool, error) {
	unsealed, err := repo.New(db).HasUnsealedMessages(ctx, projectID)
	if err != nil {
		return false, safe(err)
	}
	return unsealed, nil
}

// SeedShadow puts the projects that a configuration list names in shadow mode,
// unless they already have a mode. One that does not exist is left out.
func SeedShadow(ctx context.Context, db DBTX, projectIDs []uuid.UUID) error {
	if len(projectIDs) == 0 {
		return nil
	}
	if err := moderepo.New(db).SeedShadow(ctx, projectIDs); err != nil {
		return fmt.Errorf("seed chat transcript shadow projects: %w", safe(err))
	}
	return nil
}

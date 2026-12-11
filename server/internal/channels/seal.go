package channels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/channels/messagebodies"
	"github.com/speakeasy-api/gram/server/internal/channels/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// SealResult reports what one sealing pass did.
type SealResult struct {
	// Projects is the number of organization/project scopes visited.
	Projects int

	// Messages is the number of plaintext bodies sealed.
	Messages int

	// Pending reports that a visited project sealed a full batch, so it may
	// still keep plaintext bodies another pass can seal.
	Pending bool

	// Deferred is the number of visited projects that could not be sealed,
	// such as one whose organization key is suspended. They are logged and
	// left for a later tick rather than revisited at once.
	Deferred int

	// Next is an opaque organization/project cursor for the following pass.
	// It is empty once the pass reaches the last project with plaintext.
	Next string
}

// SealPlaintextMessages performs one bounded pass that seals message bodies
// stored in plaintext before bodies were sealed, soft-deleted messages
// included, under each organization's key.
//
// Each project is sealed in its own transaction, at most bounds.Batch messages
// per pass, and every statement is filtered by organization_id and
// project_id. A failing project is logged, counted in Deferred and skipped
// without rolling back the rest. Messages another transaction holds are
// skipped too and sealed on a later tick. The caller resumes after Next while
// it is set, and starts over while a pass reports Pending.
func SealPlaintextMessages(ctx context.Context, db *pgxpool.Pool, bodies *messagebodies.Bodies, logger *slog.Logger, bounds Retention, after string) (SealResult, error) {
	result := SealResult{Projects: 0, Messages: 0, Pending: false, Deferred: 0, Next: ""}
	if db == nil {
		return result, fmt.Errorf("%w: no database", ErrUnavailable)
	}
	var cursor retentionCursor
	if after != "" {
		if err := json.Unmarshal([]byte(after), &cursor); err != nil {
			return result, fmt.Errorf("decode channels sealing cursor: %w", err)
		}
	}
	queries := repo.New(db)
	for result.Projects < bounds.Organizations {
		page, err := queries.ListChannelsProjectsWithPlaintextMessages(ctx, repo.ListChannelsProjectsWithPlaintextMessagesParams{
			AfterOrganizationID: cursor.OrganizationID,
			AfterProjectID:      cursor.ProjectID,
			ResultLimit:         int32(min(bounds.Organizations-result.Projects, 100)), //nolint:gosec // bounded above.
		})
		if err != nil {
			return result, fmt.Errorf("list channels projects with plaintext messages: %w", err)
		}
		if len(page) == 0 {
			return result, nil
		}
		for _, project := range page {
			cursor = retentionCursor{OrganizationID: project.OrganizationID, ProjectID: project.ProjectID}
			result.Projects++
			sealed, err := sealProject(ctx, db, bodies, project, bounds.Batch)
			if err != nil {
				logger.ErrorContext(ctx, "channels message sealing failed for a project",
					attr.SlogOrganizationID(project.OrganizationID), attr.SlogProjectID(project.ProjectID.String()), attr.SlogError(err))
				result.Deferred++
				continue
			}
			result.Messages += sealed
			result.Pending = result.Pending || sealed >= bounds.Batch
		}
	}
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return result, fmt.Errorf("encode channels sealing cursor: %w", err)
	}
	result.Next = string(encoded)
	return result, nil
}

// SealingStart returns a cursor that starts a sealing traversal at a random
// project still keeping plaintext, or "" when none does. A traversal that
// starts there and wraps once to the first project still visits every one.
func SealingStart(ctx context.Context, db *pgxpool.Pool) (string, error) {
	if db == nil {
		return "", fmt.Errorf("%w: no database", ErrUnavailable)
	}
	project, err := repo.New(db).PickChannelsSealingStart(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("pick channels sealing start: %w", err)
	}
	encoded, err := json.Marshal(retentionCursor{OrganizationID: project.OrganizationID, ProjectID: project.ProjectID})
	if err != nil {
		return "", fmt.Errorf("encode channels sealing start: %w", err)
	}
	return string(encoded), nil
}

// sealProject seals up to batch of one project's plaintext bodies in one
// transaction and returns how many it sealed. The organization's key is loaded
// before the transaction opens, so KMS is never called inside it.
func sealProject(ctx context.Context, db *pgxpool.Pool, bodies *messagebodies.Bodies, project repo.ListChannelsProjectsWithPlaintextMessagesRow, batch int) (int, error) {
	if err := bodies.Prepare(ctx, project.OrganizationID); err != nil {
		return 0, fmt.Errorf("prepare channels message key: %w", err)
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin channels message sealing: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	q := repo.New(tx)
	rows, err := q.LockPlaintextMessages(ctx, repo.LockPlaintextMessagesParams{
		OrganizationID: project.OrganizationID, ProjectID: project.ProjectID,
		ResultLimit: int32(batch), //nolint:gosec // bounded by DefaultRetention.
	})
	if err != nil {
		return 0, fmt.Errorf("lock plaintext channels messages: %w", err)
	}
	for _, row := range rows {
		identity := messagebodies.Identity{ProjectID: project.ProjectID, ConversationID: row.ConversationID, MessageID: row.ID}
		sealed, err := bodies.Seal(ctx, tx, project.OrganizationID, identity, row.Body)
		if err != nil {
			return 0, fmt.Errorf("seal plaintext channels message: %w", err)
		}
		if err := q.SealPlaintextMessage(ctx, repo.SealPlaintextMessageParams{
			OrganizationID: project.OrganizationID, ProjectID: project.ProjectID,
			ID:               row.ID,
			BodyOrgEncrypted: sealed,
		}); err != nil {
			return 0, fmt.Errorf("store sealed channels message: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit channels message sealing: %w", err)
	}
	return len(rows), nil
}

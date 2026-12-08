package keys

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// IdleAPIKeyRevocationPreview is what a run started now would act on,
// without revoking anything.
type IdleAPIKeyRevocationPreview struct {
	// Organizations holds every organization with idle keys: those whose
	// kill switch was read as off, then the rest, each group by slug. A run
	// visits organizations in an order that changes daily.
	Organizations []IdleAPIKeyPreviewOrganization

	// IdleKeys counts idle keys across all organizations.
	IdleKeys int

	// Truncated reports that the key listing stopped at the preview's key
	// limit. IdleKeys and each organization's IdleKeys still count every key.
	Truncated bool

	// AsOf is the database time the snapshot was read at and the idle window
	// was measured from.
	AsOf time.Time
}

// IdleAPIKeyPreviewOrganization is one organization's idle keys.
type IdleAPIKeyPreviewOrganization struct {
	ID          string
	Slug        string
	Name        string
	AccountType string

	// Internal reports the deployment's staff organization, whose used keys
	// are idle on any plan.
	Internal bool

	// Enforced reports that this preview read the organization's dry-run kill
	// switch as off. It is false both when the switch is on and when it could
	// not be read, and a later run that reads it as off can still revoke them.
	Enforced bool

	IdleKeys int
	Keys     []IdleAPIKeyPreviewKey
}

// IdleAPIKeyPreviewKey is one idle key. It never holds the key itself.
type IdleAPIKeyPreviewKey struct {
	ID         uuid.UUID
	Name       string
	KeyPrefix  string
	ProjectID  uuid.NullUUID
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
}

// Preview lists the idle keys a run started now would act on, at most
// maxKeys of them, oldest first, and says for each organization whether the
// kill switch lets the run revoke them. It writes nothing. The listing is a
// snapshot, not a promise: a run checks every key again against live state,
// so a key used, a plan changed or a kill switch turned on meanwhile spares
// it, and a run that reaches its time budget leaves the rest for later.
//
// The counts and the listing come from one read-only snapshot measured
// against one cutoff, so the listed keys always add up to the counts unless
// the listing stopped at maxKeys. The kill switch is evaluated after the
// snapshot is released.
func (r IdleAPIKeyRevocation) Preview(ctx context.Context, maxKeys int) (IdleAPIKeyRevocationPreview, error) {
	var preview IdleAPIKeyRevocationPreview
	if r.PageSize <= 0 {
		return preview, fmt.Errorf("idle api key revocation page size must be positive, got %d", r.PageSize)
	}

	tx, err := r.DB.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:       pgx.RepeatableRead,
		AccessMode:     pgx.ReadOnly,
		DeferrableMode: pgx.NotDeferrable,
		BeginQuery:     "",
		CommitQuery:    "",
	})
	if err != nil {
		return preview, fmt.Errorf("begin idle api key preview snapshot: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	queries := repo.New(tx)

	asOf, err := queries.CurrentDatabaseTime(ctx)
	if err != nil {
		return preview, fmt.Errorf("read idle api key preview cutoff: %w", err)
	}
	preview.AsOf = asOf.Time.UTC()

	counts, err := queries.CountIdleAPIKeysByOrganization(ctx, repo.CountIdleAPIKeysByOrganizationParams{
		IdleDays:               IdleAPIKeyWindowDays,
		InternalOrganizationID: r.InternalOrganization.ID(),
		OrganizationID:         pgtype.Text{String: "", Valid: false},
		AsOf:                   asOf,
	})
	if err != nil {
		return preview, fmt.Errorf("count idle api keys: %w", err)
	}

	byID := make(map[string]int, len(counts))
	organizationIDs := make([]string, 0, len(counts))
	preview.Organizations = make([]IdleAPIKeyPreviewOrganization, 0, len(counts))
	for _, count := range counts {
		byID[count.OrganizationID] = len(preview.Organizations)
		organizationIDs = append(organizationIDs, count.OrganizationID)
		preview.IdleKeys += int(count.IdleKeys)
		preview.Organizations = append(preview.Organizations, IdleAPIKeyPreviewOrganization{
			ID:          count.OrganizationID,
			Slug:        count.OrganizationSlug.String,
			Name:        count.OrganizationName.String,
			AccountType: count.OrganizationAccountType.String,
			Internal:    r.InternalOrganization.Is(count.OrganizationID),
			Enforced:    false,
			IdleKeys:    int(count.IdleKeys),
			Keys:        nil,
		})
	}

	listed := 0
	var after repo.ListIdleAPIKeysRow
	for len(organizationIDs) > 0 && listed < maxKeys {
		pageSize := min(int(r.PageSize), maxKeys-listed)
		page, err := queries.ListIdleAPIKeys(ctx, repo.ListIdleAPIKeysParams{
			OrganizationIds:        organizationIDs,
			IdleDays:               IdleAPIKeyWindowDays,
			InternalOrganizationID: r.InternalOrganization.ID(),
			AfterCreatedAt:         after.CreatedAt,
			AfterID:                uuid.NullUUID{UUID: after.ID, Valid: after.CreatedAt.Valid},
			MaxKeys:                int32(pageSize), //nolint:gosec // pageSize is at most PageSize, an int32
			AsOf:                   asOf,
		})
		if err != nil {
			return preview, fmt.Errorf("list idle api keys: %w", err)
		}
		for _, key := range page {
			i, ok := byID[key.OrganizationID]
			if !ok {
				return preview, fmt.Errorf("idle api key %s belongs to organization %s, which the same snapshot did not count", key.ID, key.OrganizationID)
			}
			preview.Organizations[i].Keys = append(preview.Organizations[i].Keys, previewKey(key))
		}
		listed += len(page)
		if len(page) < pageSize {
			break
		}
		after = page[len(page)-1]
	}
	if err := tx.Commit(ctx); err != nil {
		return preview, fmt.Errorf("end idle api key preview snapshot: %w", err)
	}
	preview.Truncated = listed < preview.IdleKeys

	for i := range preview.Organizations {
		organization := &preview.Organizations[i]
		organization.Enforced = r.enforced(ctx, organization.ID, organization.Slug)
	}

	slices.SortStableFunc(preview.Organizations, func(a, b IdleAPIKeyPreviewOrganization) int {
		if a.Enforced != b.Enforced {
			if a.Enforced {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Slug, b.Slug)
	})
	return preview, nil
}

func previewKey(key repo.ListIdleAPIKeysRow) IdleAPIKeyPreviewKey {
	return IdleAPIKeyPreviewKey{
		ID:         key.ID,
		Name:       key.Name,
		KeyPrefix:  key.KeyPrefix,
		ProjectID:  key.ProjectID,
		CreatedAt:  key.CreatedAt.Time,
		LastUsedAt: timePtr(key.LastAccessedAt),
		ExpiresAt:  timePtr(key.ExpiresAt),
	}
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

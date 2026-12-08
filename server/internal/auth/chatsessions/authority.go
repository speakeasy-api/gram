package chatsessions

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// checkAuthority bounds mutable authority staleness before reconstructing JWT
// auth. The cache is shared by authority, never by token or user identity.
func (m *Manager) checkAuthority(ctx context.Context, claims *ChatSessionClaims, projectID uuid.UUID) error {
	key := authorityKey{organizationID: claims.OrgID, projectID: projectID, hasAPIKey: claims.APIKeyID != "", apiKeyID: uuid.Nil}
	if key.hasAPIKey {
		id, err := uuid.Parse(claims.APIKeyID)
		if err != nil {
			return oops.C(oops.CodeUnauthorized)
		}
		key.apiKeyID = id
	}
	if m.db == nil {
		return oops.E(oops.CodeUnexpected, nil, "chat session authority store is not configured")
	}
	verdict, err := m.authority.get(ctx, key)
	if err != nil {
		return oops.E(oops.CodeUnavailable, err, "check chat session authority").LogError(ctx, m.logger)
	}
	// Recheck at consumption, including callers returning from a shared refresh.
	if !m.authority.now().Before(verdict.validUntil) {
		return oops.E(oops.CodeUnavailable, nil, "chat session authority expired during admission")
	}
	if !verdict.allowed {
		return oops.C(oops.CodeUnauthorized)
	}
	return nil
}

func (m *Manager) readAuthority(ctx context.Context, key authorityKey) (authorityObservation, error) {
	row, err := keysrepo.New(m.db).GetChatSessionAuthority(ctx, keysrepo.GetChatSessionAuthorityParams{
		OrganizationID: key.organizationID, ProjectID: key.projectID, HasApiKey: key.hasAPIKey, ApiKeyID: key.apiKeyID,
	})
	if err != nil {
		return authorityObservation{}, fmt.Errorf("read chat session authority: %w", err)
	}
	observation := authorityObservation{allowed: row.Allowed, observedAt: row.ObservedAt.Time, expiresAt: time.Time{}}
	if row.KeyExpiresAt.Valid {
		observation.expiresAt = row.KeyExpiresAt.Time
	}
	return observation, nil
}

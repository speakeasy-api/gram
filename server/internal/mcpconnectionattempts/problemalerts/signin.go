package problemalerts

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

// SignInProvider is a global sign-in provider; the zero value is none.
type SignInProvider struct {
	ID   uuid.UUID
	Slug string
}

// SignInProviders is, for each problem signing in to the service, the global sign-in provider every
// failure goes through, zero when there is none, more than one, or a failure that cannot be attributed.
// Each server's provider is chosen as serving chooses it (see consentBackendConfigurations in the mcp
// package): with fromAssociations, the one provider of its live client associations, else its column.
func SignInProviders(ctx context.Context, db repo.DBTX, p Project, fromAssociations bool) ([]SignInProvider, error) {
	out := make([]SignInProvider, len(p.Problems))
	servers := map[uuid.UUID]bool{}
	for _, problem := range p.Problems {
		if problem.Part != mcpconnectionattempts.PartServiceSignIn {
			continue
		}
		for _, e := range problem.Episodes {
			if id, err := uuid.Parse(e.BackingServerID()); err == nil {
				servers[id] = true
			}
		}
	}
	if len(servers) == 0 {
		return out, nil
	}
	rows, err := repo.New(db).ListServerSignInProviders(ctx, repo.ListServerSignInProvidersParams{ServerIds: slices.Collect(maps.Keys(servers)), ProjectID: p.ProjectID})
	if err != nil {
		return out, fmt.Errorf("list sign-in providers of servers: %w", err)
	}
	issuers := make(map[string]uuid.UUID, len(rows))
	for _, row := range rows {
		issuer := row.RemoteSessionIssuerID
		if fromAssociations {
			issuer = remotesessions.AssociationIssuerFromProviders(row.AssociationProviderIds).Provider
		}
		if issuer.Valid {
			issuers[row.ServerID.String()] = issuer.UUID
		}
	}
	globals, err := repo.New(db).ListGlobalSignInProviders(ctx, slices.Collect(maps.Values(issuers)))
	if err != nil {
		return out, fmt.Errorf("list global sign-in providers: %w", err)
	}
	slugs := make(map[uuid.UUID]string, len(globals))
	for _, row := range globals {
		slugs[row.ID] = row.Slug
	}
	for i, problem := range p.Problems {
		if problem.Part != mcpconnectionattempts.PartServiceSignIn {
			continue
		}
		shared := uuid.Nil
		for j, e := range problem.Episodes {
			issuer, ok := issuers[e.BackingServerID()]
			if !ok || (j > 0 && issuer != shared) {
				shared = uuid.Nil
				break
			}
			shared = issuer
		}
		if slug, ok := slugs[shared]; ok {
			out[i] = SignInProvider{ID: shared, Slug: slug}
		}
	}
	return out, nil
}

package marketplace

import (
	"context"
	"errors"
)

// Upstream describes a private GitHub repo that the proxy fronts and the
// short-lived access token to authenticate against it.
type Upstream struct {
	// Token is the opaque URL-as-secret identifier the proxy serves under.
	// Carried for logging and audit; not part of the GitHub auth.
	Token string
	// Owner and Repo identify the upstream GitHub repository.
	Owner string
	Repo  string
	// AccessToken authenticates against GitHub. Used as the password slot of
	// HTTP Basic auth (with username "x-access-token") for git Smart HTTP, and
	// as a Bearer token for the REST API.
	AccessToken string
}

var ErrNotFound = errors.New("upstream not found for token")

// ErrUpstreamUnavailable means GitHub failed while the token was resolved,
// for example while checking the bound repository or minting its credential.
// The failure is GitHub's, not ours.
var ErrUpstreamUnavailable = errors.New("upstream unavailable")

// Resolver maps an opaque URL token to the upstream repo it fronts. The
// production implementation is DBResolver, which checks a stored repository
// binding and resolves a repository-scoped GitHub credential.
type Resolver interface {
	Resolve(ctx context.Context, token string) (Upstream, error)
}

package catalogpromotion

import (
	"context"
	"errors"
	"net"

	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

// RepositoryTokenMinter mints GitHub App installation tokens restricted to one
// owner/name repository and a set of permissions. *github.Client implements
// it and refuses a token GitHub grants for another owner's repository.
type RepositoryTokenMinter interface {
	RepositoryToken(ctx context.Context, installationID int64, repository string, permissions map[string]string) (string, error)
}

// guidePermissions are the only permissions guide delivery requests: file and
// label request issues, and read the guide folders and open pull requests that
// decide whether a request is needed.
func guidePermissions() map[string]string {
	return map[string]string{"issues": "write", "contents": "read", "pull_requests": "read", "metadata": "read"}
}

type appTokens struct {
	app            RepositoryTokenMinter
	installationID int64
	repository     string
}

// GitHubAppTokens returns a TokenSource that mints short-lived installation
// tokens for the guide repository only, so no long-lived GitHub credential is
// stored. repository is owner/name; the installation must belong to the owner.
func GitHubAppTokens(app RepositoryTokenMinter, installationID int64, repository string) TokenSource {
	if repository == "" {
		repository = DefaultGitHubRepository
	}
	return &appTokens{app: app, installationID: installationID, repository: repository}
}

func (t *appTokens) Token(ctx context.Context) (string, error) {
	if !repositoryPattern.MatchString(t.repository) {
		return "", deliveryError(ErrorConfiguration, "invalid_repository", "invalid guide repository", nil)
	}
	token, err := t.app.RepositoryToken(ctx, t.installationID, t.repository, guidePermissions())
	if err == nil {
		return token, nil
	}
	// Only throttling and provider or network outages are worth retrying. A
	// rejected key, a missing permission or an installation without the
	// repository needs an operator, and must not burn the retry budget.
	if limit, ok := errors.AsType[*ghclient.RateLimitError](err); ok {
		failure := deliveryError(ErrorTransient, "rate_limited", "guide repository token was rate limited", err)
		failure.RetryAfter = limit.RetryAfter
		if failure.RetryAfter <= 0 {
			failure.RetryAfter = defaultRateLimitDelay
		}
		return "", failure
	}
	var netErr net.Error
	if ctx.Err() != nil || errors.Is(err, ghclient.ErrServerError) || errors.As(err, &netErr) {
		return "", deliveryError(ErrorTransient, "token_unavailable", "could not mint guide repository token", err)
	}
	return "", deliveryError(ErrorConfiguration, "github_app_token", "GitHub App could not mint a guide repository token", err)
}

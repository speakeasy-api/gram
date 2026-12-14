package admin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

const (
	pluginRepositoryMigrationPageSize   = 100
	pluginRepositoryMigrationSearchSize = 8
	pluginRepositoryMigrationBatchSize  = 50
	pluginRepositoryEvidenceMax         = 1024
	// The preferred recovery name, then fresh suffixed names, so an orphan
	// left by an earlier ambiguous create cannot block recovery forever.
	pluginRepositoryRecoveryNameAttempts = 3
)

// Permit one full batch immediately, then replenish slowly to leave room for
// publishing in the shared GitHub installation quota. Previews, applies and
// reprovisioning all draw from this budget.
var pluginRepositoryGitHubRate = ratelimit.PerMinute(10).WithBurst(pluginRepositoryMigrationBatchSize)

// The bucket lives in Redis and is keyed by installation, so a new session or
// another admin replica cannot reset it.
func newPluginRepositoryGitHubLimit(redisClient *redis.Client) *ratelimit.Limiter {
	return ratelimit.New(ratelimit.NewRedisStore(redisClient), "admin-plugin-repository-github", pluginRepositoryGitHubRate)
}

func pluginRepositoryGitHubBudgetKey(installationID int64) string {
	return strconv.FormatInt(installationID, 10)
}

var (
	errPluginRepositoryBudgetUnchecked = errors.New("the GitHub request limit could not be checked; try again later")
	errPluginRepositoryBudgetExhausted = errors.New("the GitHub request limit for repository migrations was reached; try again later")
)

func (s *Service) chargePluginRepositoryGitHub(ctx context.Context, installationID int64) error {
	budget, err := s.pluginRepositoryGitHubLimit.Allow(ctx, pluginRepositoryGitHubBudgetKey(installationID))
	if err != nil {
		s.logger.WarnContext(ctx, "check plugin repository GitHub budget", attr.SlogError(err))
		return errPluginRepositoryBudgetUnchecked
	}
	if !budget.Allowed {
		return errPluginRepositoryBudgetExhausted
	}
	return nil
}

func (s *Service) SetPluginRepositoryGitHub(config *plugins.GitHubConfig) {
	s.pluginRepositoryGitHub = config
}

// Listing and dry runs require a verified staff session. Both mutation routes
// additionally require a current platform administrator, independent of the
// admin session's cached identity.
func (s *Service) authorizePluginRepositoryMigration(ctx context.Context, write bool) error {
	auth, ok := contextvalues.GetAdminAuthContext(ctx)
	if !ok || auth == nil || auth.SessionID == "" || auth.OIDCSubject == "" {
		return oops.C(oops.CodeUnauthorized)
	}
	if !write {
		return nil
	}
	if strings.TrimSpace(auth.Email) == "" {
		return oops.C(oops.CodeForbidden)
	}
	admin, err := usersrepo.New(s.db).IsPlatformAdminEmail(ctx, auth.Email)
	if err != nil {
		return oops.E(oops.CodeUnavailable, err, "check platform admin permission").LogError(ctx, s.logger)
	}
	if !admin {
		return oops.E(oops.CodeForbidden, nil, "platform admin required")
	}
	return nil
}

func (s *Service) ListPluginRepositoryMigrations(ctx context.Context, payload *gen.ListPluginRepositoryMigrationsPayload) (*gen.AdminPluginRepositoryMigrationList, error) {
	if err := s.authorizePluginRepositoryMigration(ctx, false); err != nil {
		return nil, err
	}
	var after uuid.UUID
	if payload.After != nil {
		var err error
		after, err = parsePluginRepositoryProjectID(*payload.After)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid project cursor")
		}
	}
	search, pageSize := "", int32(pluginRepositoryMigrationPageSize)
	if payload.Search != nil {
		search = strings.TrimSpace(*payload.Search)
		if n := utf8.RuneCountInString(search); n < 2 || n > 128 || !utf8.ValidString(search) || strings.ContainsRune(search, 0) {
			return nil, oops.E(oops.CodeBadRequest, nil, "search must contain 2 to 128 valid UTF-8 characters without NUL")
		}
		pageSize = pluginRepositoryMigrationSearchSize
	}
	var projectID uuid.NullUUID
	if payload.ProjectID != nil {
		id, err := parsePluginRepositoryProjectID(*payload.ProjectID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid project ID")
		}
		projectID = uuid.NullUUID{UUID: id, Valid: true}
	}
	rows, err := repo.New(s.db).AdminListPluginRepositoryMigrations(ctx, repo.AdminListPluginRepositoryMigrationsParams{
		AfterProjectID:  after,
		SearchProjectID: projectID,
		SearchTerm:      search,
		PageSize:        pageSize + 1,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin repository migrations").LogError(ctx, s.logger)
	}
	result := &gen.AdminPluginRepositoryMigrationList{NextCursor: nil, Items: make([]*gen.AdminPluginRepositoryMigration, 0, min(len(rows), int(pageSize)))}
	if len(rows) > int(pageSize) {
		rows = rows[:pageSize]
		cursor := rows[len(rows)-1].ProjectID.String()
		result.NextCursor = &cursor
	}
	for _, row := range rows {
		var repositoryID *string
		if row.Bound && row.RepositoryID > 0 {
			repositoryID = new(strconv.FormatInt(row.RepositoryID, 10))
		}
		result.Items = append(result.Items, &gen.AdminPluginRepositoryMigration{
			ProjectID: row.ProjectID.String(), OrganizationID: row.OrganizationID,
			ProjectName: row.ProjectName, ProjectSlug: row.ProjectSlug,
			RepoOwner: row.RepoOwner, RepoName: row.RepoName, Bound: row.Bound,
			RepositoryID: repositoryID,
		})
	}
	return result, nil
}

func (s *Service) ApplyPluginRepositoryMigrations(ctx context.Context, payload *gen.ApplyPluginRepositoryMigrationsPayload) (*gen.AdminPluginRepositoryMigrationApplyResult, error) {
	if err := s.authorizePluginRepositoryMigration(ctx, !payload.DryRun); err != nil {
		return nil, err
	}
	if len(payload.Entries) == 0 || len(payload.Entries) > pluginRepositoryMigrationBatchSize {
		return nil, oops.E(oops.CodeBadRequest, nil, "provide between 1 and 50 repository attestations")
	}
	// Reject ambiguous batches before verifying or writing any entry. Compare
	// canonical IDs so case and leading zeroes cannot hide duplicates.
	projects := make(map[uuid.UUID]struct{}, len(payload.Entries))
	repositories := make(map[int64]struct{}, len(payload.Entries))
	for _, entry := range payload.Entries {
		if entry == nil {
			continue
		}
		if id, err := parsePluginRepositoryProjectID(entry.ProjectID); err == nil {
			if _, duplicate := projects[id]; duplicate {
				return nil, oops.E(oops.CodeBadRequest, nil, "a project ID appears more than once")
			}
			projects[id] = struct{}{}
		}
		if id, err := parsePluginRepositoryID(entry.RepositoryID); err == nil {
			if _, duplicate := repositories[id]; duplicate {
				return nil, oops.E(oops.CodeBadRequest, nil, "a repository ID appears more than once")
			}
			repositories[id] = struct{}{}
		}
	}
	result := &gen.AdminPluginRepositoryMigrationApplyResult{Items: make([]*gen.AdminPluginRepositoryMigrationOutcome, 0, len(payload.Entries))}
	for _, entry := range payload.Entries {
		if entry == nil {
			result.Items = append(result.Items, &gen.AdminPluginRepositoryMigrationOutcome{ProjectID: "", Status: "conflict", Message: "An attestation is required."})
			continue
		}
		// Each row has its own timeout and transaction, so a failed row cannot
		// roll back successful rows or make the operator guess which committed.
		rowCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		status, message := s.applyPluginRepositoryMigration(rowCtx, entry, payload.DryRun)
		cancel()
		result.Items = append(result.Items, &gen.AdminPluginRepositoryMigrationOutcome{ProjectID: entry.ProjectID, Status: status, Message: message})
	}
	return result, nil
}

func parsePluginRepositoryProjectID(value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil || id.String() != strings.ToLower(value) {
		return uuid.Nil, fmt.Errorf("expected a canonical project UUID")
	}
	return id, nil
}

func parsePluginRepositoryID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 || strings.TrimLeft(value, "0123456789") != "" {
		return 0, fmt.Errorf("expected a positive decimal GitHub repository ID")
	}
	return id, nil
}

// pluginRepositoryRejected reports GitHub answers that definitively refuse the
// repository ID, name or visibility. Anything else may be transient and must
// never be read as evidence either way.
func pluginRepositoryRejected(err error) bool {
	return errors.Is(err, ghclient.ErrRepositoryConflict) ||
		errors.Is(err, ghclient.ErrRepositoryNotAccessible) ||
		errors.Is(err, ghclient.ErrRepoNotFound)
}

func (s *Service) applyPluginRepositoryMigration(ctx context.Context, entry *gen.AdminPluginRepositoryMigrationEntry, dryRun bool) (string, string) {
	projectID, err := parsePluginRepositoryProjectID(entry.ProjectID)
	if err != nil {
		return "conflict", "A canonical project UUID is required."
	}
	repositoryID, err := parsePluginRepositoryID(entry.RepositoryID)
	if err != nil {
		return "conflict", "A positive decimal GitHub repository ID is required."
	}
	evidence := strings.TrimSpace(entry.Evidence)
	if evidence == "" || len(evidence) > pluginRepositoryEvidenceMax {
		return "conflict", "A reference to independent historical evidence is required (at most 1024 bytes)."
	}
	replacing := entry.ReplaceRepositoryID != nil
	var replaceID int64
	if replacing {
		if replaceID, err = parsePluginRepositoryID(*entry.ReplaceRepositoryID); err != nil {
			return "conflict", "The repository ID to replace must be a positive decimal GitHub repository ID."
		}
	} else if entry.RepositoryName != nil {
		return "conflict", "A repository name can only be supplied when replacing a binding."
	}
	config := s.pluginRepositoryGitHub
	logger := s.logger.With(attr.SlogProjectID(projectID.String()))

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return s.pluginRepositoryMigrationUnavailable(ctx, err)
	}
	defer rollbackPluginRepositoryMigration(ctx, tx)
	q, bindings := repo.New(tx), pluginsrepo.New(tx)
	if err := bindings.LockPluginRepositoryBinding(ctx, projectID); err != nil {
		return s.pluginRepositoryMigrationUnavailable(ctx, err)
	}
	existing, err := bindings.GetPluginRepositoryBinding(ctx, projectID)
	hasBinding := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return s.pluginRepositoryMigrationUnavailable(ctx, err)
	}
	if !replacing && hasBinding {
		if existing.RepositoryID == repositoryID {
			return "already_bound", "This project is already bound to the specified repository ID."
		}
		return "conflict", "This project already has a different repository binding. Use Reprovision to create a new repository. No binding was changed."
	}
	connection, err := q.AdminGetPluginRepositoryMigration(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "conflict", "The project has no existing plugin repository to migrate."
	}
	if err != nil {
		return s.pluginRepositoryMigrationUnavailable(ctx, err)
	}
	if config == nil {
		return "unavailable", "Plugin GitHub publishing is not configured."
	}
	owner := strings.ToLower(config.Org)
	name := strings.ToLower(connection.RepoName)
	if entry.RepositoryName != nil {
		name = strings.ToLower(strings.TrimSpace(*entry.RepositoryName))
	}

	var previous *pluginsrepo.PluginRepositoryBinding
	if replacing {
		if !hasBinding {
			return "conflict", "This project has no repository binding to replace."
		}
		if existing.RepositoryID == repositoryID && existing.InstallationID == config.InstallationID &&
			strings.EqualFold(existing.RepoOwner, owner) && strings.EqualFold(existing.RepoName, name) &&
			connection.InstallationID == existing.InstallationID &&
			strings.EqualFold(connection.RepoOwner, existing.RepoOwner) && strings.EqualFold(connection.RepoName, existing.RepoName) {
			return "already_bound", "This project is already bound to the specified repository at this location."
		}
		if existing.RepositoryID != replaceID {
			return "conflict", "The project's current binding does not match the repository ID to replace. Refresh the inventory."
		}
		if existing.RepositoryID != repositoryID {
			return "precondition_failed", "A different repository cannot inherit the marketplace URL. Use Reprovision to create a new repository. No binding was changed."
		}
		previous = &existing
	} else if connection.InstallationID != config.InstallationID || !strings.EqualFold(connection.RepoOwner, config.Org) {
		return "conflict", "The stored destination does not match the configured GitHub installation and owner."
	}
	// The same repository at a new location keeps its contents and publication
	// state. A different repository must be freshly created by Reprovision.
	sameRepository := previous != nil && previous.RepositoryID == repositoryID
	if !sameRepository {
		if _, err := q.AdminFindPluginRepositoryID(ctx, repositoryID); err == nil {
			return "conflict", "This repository ID is already bound to another project or was retired."
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return s.pluginRepositoryMigrationUnavailable(ctx, err)
		}
	}
	if err := s.chargePluginRepositoryGitHub(ctx, config.InstallationID); err != nil {
		return "unavailable", err.Error()
	}
	// The input is the only source of the ID. Using an ID-scoped token ensures
	// a name that was reused for a different repository cannot be verified.
	_, err = config.Client.ForRepository(ctx, config.InstallationID, repositoryID, owner, name)
	if err != nil {
		if pluginRepositoryRejected(err) {
			logger.InfoContext(ctx, "GitHub rejected plugin repository binding", attr.SlogError(err))
			return "conflict", "GitHub did not verify the repository identity, access, or privacy."
		}
		logger.WarnContext(ctx, "verify plugin repository binding with GitHub", attr.SlogError(err))
		return "unavailable", "GitHub could not verify this repository with the specified ID."
	}
	if dryRun {
		return "verified", "GitHub verified this repository; no binding was written."
	}
	if err := lockPluginRepositoryMigrationConnection(ctx, q, projectID, connection); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "conflict", "The stored repository destination changed during verification."
		}
		return s.pluginRepositoryMigrationUnavailable(ctx, err)
	}
	binding := pluginsrepo.InsertPluginRepositoryBindingParams{
		ProjectID: projectID, RepositoryID: repositoryID, RepoOwner: owner,
		RepoName: name, InstallationID: config.InstallationID,
	}
	if err := writePluginRepositoryBinding(ctx, q, bindings, binding, previous); err != nil {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pgerrcode.UniqueViolation {
			return "conflict", "This project, repository ID, or repository location was claimed by another operation."
		}
		return s.pluginRepositoryMigrationUnavailable(ctx, err)
	}
	if err := logPluginRepositoryMigration(ctx, tx, connection.OrganizationID, binding, previous, evidence, false); err != nil {
		logger.ErrorContext(ctx, "record plugin repository binding audit", attr.SlogError(err))
		return "failed", "The audit record could not be written, so no binding was saved. Retry later."
	}
	if err := tx.Commit(ctx); err != nil {
		return s.pluginRepositoryMigrationUnavailable(ctx, err)
	}
	if previous != nil {
		return "bound", "Repository binding replaced."
	}
	return "bound", "Repository binding recorded."
}

// writePluginRepositoryBinding records binding for its project. With a
// previous binding for the same repository ID it moves that binding and the
// connection in place. Different-ID replacements must use Reprovision instead.
func writePluginRepositoryBinding(ctx context.Context, q *repo.Queries, bindings *pluginsrepo.Queries, binding pluginsrepo.InsertPluginRepositoryBindingParams, previous *pluginsrepo.PluginRepositoryBinding) error {
	expectOne := func(count int64, err error, what string) error {
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if count != 1 {
			return fmt.Errorf("%s: unexpected number of rows updated: %d", what, count)
		}
		return nil
	}
	if previous != nil && previous.RepositoryID == binding.RepositoryID {
		count, err := q.AdminRelocatePluginRepositoryBinding(ctx, repo.AdminRelocatePluginRepositoryBindingParams{
			ProjectID: binding.ProjectID, RepositoryID: binding.RepositoryID,
			InstallationID: binding.InstallationID, RepoOwner: binding.RepoOwner, RepoName: binding.RepoName,
		})
		if err := expectOne(count, err, "relocate repository binding"); err != nil {
			return err
		}
		count, err = q.AdminRelocatePluginRepositoryConnection(ctx, repo.AdminRelocatePluginRepositoryConnectionParams{
			ProjectID: binding.ProjectID, InstallationID: binding.InstallationID, RepoOwner: binding.RepoOwner, RepoName: binding.RepoName,
		})
		return expectOne(count, err, "relocate repository connection")
	}
	if previous != nil {
		return errors.New("different repository binding requires Reprovision")
	}
	if err := bindings.InsertPluginRepositoryBinding(ctx, binding); err != nil {
		return fmt.Errorf("insert repository binding: %w", err)
	}
	return nil
}

// Reprovision preserves resolved intent, never the legacy delivery default.
func reprovisionPluginRepositoryConnection(ctx context.Context, q *repo.Queries, binding pluginsrepo.InsertPluginRepositoryBindingParams, desired bool) (int64, error) {
	count, err := q.AdminReprovisionPluginRepository(ctx, repo.AdminReprovisionPluginRepositoryParams{
		ProjectID: binding.ProjectID, RepoOwner: binding.RepoOwner, RepoName: binding.RepoName, InstallationID: binding.InstallationID,
		ObservabilityDesired: desired,
	})
	if err != nil {
		return 0, fmt.Errorf("reset replacement publication state: %w", err)
	}
	return count, nil
}

func lockPluginRepositoryMigrationConnection(ctx context.Context, q *repo.Queries, projectID uuid.UUID, connection repo.AdminGetPluginRepositoryMigrationRow) error {
	_, err := q.AdminLockPluginRepositoryMigrationConnection(ctx, repo.AdminLockPluginRepositoryMigrationConnectionParams{
		ProjectID: projectID, InstallationID: connection.InstallationID, RepoOwner: connection.RepoOwner, RepoName: connection.RepoName,
	})
	if err != nil {
		return fmt.Errorf("lock current repository connection: %w", err)
	}
	return nil
}

func (s *Service) pluginRepositoryMigrationUnavailable(ctx context.Context, err error) (string, string) {
	s.logger.ErrorContext(ctx, "plugin repository migration database operation failed", attr.SlogError(err))
	return "unavailable", "The database operation did not confirm a result. Check the current binding before retrying."
}

func rollbackPluginRepositoryMigration(ctx context.Context, tx pgx.Tx) {
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(rollbackCtx)
}

func logPluginRepositoryMigration(ctx context.Context, tx pgx.Tx, organizationID string, binding pluginsrepo.InsertPluginRepositoryBindingParams, previous *pluginsrepo.PluginRepositoryBinding, evidence string, recovery bool) error {
	actor, displayName, _ := adminActor(ctx)
	var previousLocation *audit.PluginRepositoryBindingLocation
	if previous != nil {
		previousLocation = &audit.PluginRepositoryBindingLocation{
			RepositoryID: strconv.FormatInt(previous.RepositoryID, 10), InstallationID: strconv.FormatInt(previous.InstallationID, 10),
			RepositoryOwner: previous.RepoOwner, RepositoryName: previous.RepoName,
		}
	}
	if err := audit.NewLogger().LogPluginRepositoryBinding(ctx, tx, audit.LogPluginRepositoryBindingEvent{
		OrganizationID: organizationID, ProjectID: binding.ProjectID, Actor: actor, ActorDisplayName: displayName,
		RepositoryID: strconv.FormatInt(binding.RepositoryID, 10), InstallationID: strconv.FormatInt(binding.InstallationID, 10),
		RepositoryOwner: binding.RepoOwner, RepositoryName: binding.RepoName, Evidence: evidence, Reprovisioned: recovery,
		Previous: previousLocation,
	}); err != nil {
		return fmt.Errorf("record repository binding audit: %w", err)
	}
	return nil
}

// pluginRepositoryRecoveryName returns the preferred recovery name on the
// first attempt and a fresh random suffix on later ones. Each name is used for
// a create only; an existing repository at any of them is never adopted.
func pluginRepositoryRecoveryName(projectID uuid.UUID, attempt int) string {
	name := "plugins-" + projectID.String() + "-recovery"
	if attempt == 0 {
		return name
	}
	return name + "-" + strings.ToLower(rand.Text()[:8])
}

func (s *Service) ReprovisionPluginRepository(ctx context.Context, payload *gen.ReprovisionPluginRepositoryPayload) (*gen.AdminPluginRepositoryReprovisionResult, error) {
	if err := s.authorizePluginRepositoryMigration(ctx, true); err != nil {
		return nil, err
	}
	projectID, err := parsePluginRepositoryProjectID(payload.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid project UUID")
	}
	reason := strings.TrimSpace(payload.Reason)
	if reason == "" || len(reason) > pluginRepositoryEvidenceMax {
		return nil, oops.E(oops.CodeBadRequest, nil, "provide a recovery reason of at most 1024 bytes")
	}
	replacing := payload.ReplaceRepositoryID != nil
	var replaceID int64
	if replacing {
		if replaceID, err = parsePluginRepositoryID(*payload.ReplaceRepositoryID); err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid repository ID to replace")
		}
	}
	config := s.pluginRepositoryGitHub
	if config == nil {
		return nil, oops.E(oops.CodeUnavailable, nil, "plugin GitHub publishing is not configured")
	}
	logger := s.logger.With(attr.SlogProjectID(projectID.String()))

	// Finish recording an externally created repository even if the request
	// disconnects. This bound also limits lock time if GitHub stalls.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	defer rollbackPluginRepositoryMigration(ctx, tx)
	q, bindings := repo.New(tx), pluginsrepo.New(tx)
	if err := bindings.LockPluginRepositoryBinding(ctx, projectID); err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	existing, err := bindings.GetPluginRepositoryBinding(ctx, projectID)
	hasBinding := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	var previous *pluginsrepo.PluginRepositoryBinding
	switch {
	case replacing && !hasBinding:
		return nil, oops.E(oops.CodeConflict, nil, "this project has no repository binding to replace")
	case replacing && existing.RepositoryID != replaceID:
		return nil, oops.E(oops.CodeConflict, nil, "the project's current binding does not match the repository ID to replace; refresh the inventory")
	case replacing:
		previous = &existing
	case hasBinding:
		return nil, oops.E(oops.CodeConflict, nil, "this project already has a repository binding; replace it explicitly")
	}
	connection, err := q.AdminGetPluginRepositoryMigration(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeNotFound, nil, "no existing plugin repository to reprovision")
	}
	if err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	// Recovering an unbound project must not move it to another installation
	// or owner: the publisher would refuse the result. Only an explicit
	// replacement may move a binding to the configured installation.
	if previous == nil && (connection.InstallationID != config.InstallationID || !strings.EqualFold(connection.RepoOwner, config.Org)) {
		return nil, oops.E(oops.CodeConflict, nil, "the stored destination does not match the configured GitHub installation and owner")
	}
	if err := lockPluginRepositoryMigrationConnection(ctx, q, projectID, connection); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeConflict, nil, "the stored repository destination changed before recovery")
		}
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	settings, err := bindings.GetMarketplaceSettings(ctx, projectID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	source, err := bindings.GetGitHubConnection(ctx, projectID)
	if err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	desired, err := plugins.RecoveryObservabilityIntent(settings.ObservabilityEnabled, source)
	if err != nil || !desired.Valid {
		return nil, oops.E(oops.CodeFailedPrecondition, err, "Choose whether to enable observability in this project's marketplace settings before reprovisioning the repository. Historical publication metadata does not establish that preference.")
	}
	// Only a hooks-enabled replacement needs current hooks rollout clearance.
	if desired.Bool && !plugins.HooksRolloutEligible(ctx, s.logger, s.db, s.staffOrg, connection.OrganizationID) {
		return nil, oops.E(oops.CodeFailedPrecondition, nil, "the organization is not cleared for the current hooks version; clear it in Hooks rollout before provisioning a new repository")
	}
	if err := s.chargePluginRepositoryGitHub(ctx, config.InstallationID); err != nil {
		return nil, oops.E(oops.CodeUnavailable, err, "%s", err.Error())
	}
	owner := strings.ToLower(config.Org)
	// Never look up, adopt, or delete a repository by name: only a successful
	// create proves its identity. When an earlier ambiguous create left a
	// repository at the preferred name, fall back to fresh names.
	var name string
	var newID int64
	for attempt := range pluginRepositoryRecoveryNameAttempts {
		name = pluginRepositoryRecoveryName(projectID, attempt)
		newID, err = config.Client.CreatePrivateRepository(ctx, config.InstallationID, owner, name)
		if !errors.Is(err, ghclient.ErrRepositoryNameTaken) {
			break
		}
		logger.InfoContext(ctx, "plugin repository recovery name is taken; trying a fresh name", attr.SlogError(err))
	}
	if errors.Is(err, ghclient.ErrRepositoryNameTaken) {
		return nil, oops.E(oops.CodeConflict, err, "every recovery repository name tried is already in use; reconcile earlier recovery attempts before retrying").LogWarn(ctx, logger)
	}
	if err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnavailable, err)
	}
	if _, err := config.Client.ForRepository(ctx, config.InstallationID, newID, owner, name); err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnavailable, err)
	}
	binding := pluginsrepo.InsertPluginRepositoryBindingParams{
		ProjectID: projectID, RepositoryID: newID, RepoOwner: owner,
		RepoName: name, InstallationID: config.InstallationID,
	}
	if previous != nil {
		count, err := q.AdminRetirePluginRepositoryBinding(ctx, repo.AdminRetirePluginRepositoryBindingParams{ProjectID: projectID, RepositoryID: previous.RepositoryID})
		if err != nil {
			return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
		}
		if count != 1 {
			return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, fmt.Errorf("unexpected number of repository bindings retired: %d", count))
		}
	}
	if err := bindings.InsertPluginRepositoryBinding(ctx, binding); err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	count, err := reprovisionPluginRepositoryConnection(ctx, q, binding, desired.Bool)
	if err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	if count != 1 {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, fmt.Errorf("unexpected number of plugin repository connections updated: %d", count))
	}
	if err := logPluginRepositoryMigration(ctx, tx, connection.OrganizationID, binding, previous, reason, true); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "record repository recovery audit; no binding was saved").LogError(ctx, logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, s.pluginRepositoryRecoveryFailure(ctx, oops.CodeUnexpected, err)
	}
	return &gen.AdminPluginRepositoryReprovisionResult{
		Status:  "publish_needed",
		Message: "A new private repository is bound. The marketplace install URL is unchanged. Publish plugins for this project to populate the new repository.",
	}, nil
}

func (s *Service) pluginRepositoryRecoveryFailure(ctx context.Context, code oops.Code, err error) error {
	return oops.E(code, err, "could not confirm recovery; check the current binding before retrying").LogError(ctx, s.logger)
}

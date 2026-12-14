package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

type githubProvisioner struct{ *ghclient.Client }

func (g githubProvisioner) ForRepository(ctx context.Context, installationID, repositoryID int64, owner, name string) (GitHubRepository, error) {
	client, err := g.Client.ForRepository(ctx, installationID, repositoryID, owner, name)
	if err != nil {
		return nil, fmt.Errorf("scope GitHub repository: %w", err)
	}
	return client, nil
}

// projectRepository only opens a verified binding that exactly matches the
// requested destination. Reads never provision a repository.
func (s *Service) projectRepository(ctx context.Context, projectID uuid.UUID, owner, name string) (GitHubRepository, error) {
	client, _, err := s.resolveProjectRepository(ctx, projectID, owner, name, nil)
	return client, err
}

// repositoryProvisioning authorizes resolveProjectRepository to create and bind
// a new repository when the project has none, and attributes the binding.
type repositoryProvisioning struct {
	// OrganizationID owns the project the repository is bound to.
	OrganizationID string

	// Actor is recorded as the author of the binding.
	Actor publishActor

	// Conn already owns the project repository lock.
	Conn *pgxpool.Conn
}

// resolveProjectRepository never binds a pre-existing GitHub repository by
// name. Only the identity from a successful creation can authorize future I/O.
// When there is no GitHub connection yet, an earlier failed publish may have
// already recorded the destination (including a suffix); the binding wins.
// A nil provision only opens an existing binding.
func (s *Service) resolveProjectRepository(ctx context.Context, projectID uuid.UUID, owner, name string, provision *repositoryProvisioning) (GitHubRepository, string, error) {
	allowCreate := provision != nil
	installationID := s.github.InstallationID
	binding, err := s.repo.GetPluginRepositoryBinding(ctx, projectID)
	switch {
	case err == nil:
		if allowCreate {
			name = binding.RepoName
		}
		if binding.InstallationID != installationID || !strings.EqualFold(binding.RepoOwner, owner) || !strings.EqualFold(binding.RepoName, name) {
			return nil, "", fmt.Errorf("%w: repository binding does not match the requested destination", ErrGitHubRepoConflict)
		}
		client, err := s.github.Client.ForRepository(ctx, installationID, binding.RepositoryID, owner, name)
		if err != nil {
			return nil, "", fmt.Errorf("verify bound GitHub repository: %w", err)
		}
		return client, name, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, "", fmt.Errorf("get repository binding: %w", err)
	case !allowCreate:
		return nil, "", fmt.Errorf("%w: no verified repository binding", ErrGitHubRepoConflict)
	}
	binding, err = s.provisionProjectRepository(ctx, projectID, owner, name, *provision)
	if err != nil {
		return nil, "", err
	}
	if binding.InstallationID != installationID || !strings.EqualFold(binding.RepoOwner, owner) {
		return nil, "", fmt.Errorf("%w: repository binding does not match the requested destination", ErrGitHubRepoConflict)
	}
	client, err := s.github.Client.ForRepository(ctx, installationID, binding.RepositoryID, binding.RepoOwner, binding.RepoName)
	if err != nil {
		return nil, "", fmt.Errorf("verify newly bound GitHub repository: %w", err)
	}
	return client, binding.RepoName, nil
}

// repositoryResolutionError maps a failure to open or provision the project's
// repository to the API error shared by every publish path.
func (s *Service) repositoryResolutionError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrGitHubRepoConflict):
		return oops.E(oops.CodeConflict, err, "verify plugin repository").LogWarn(ctx, s.logger)
	case errors.Is(err, ghclient.ErrRepositoryNotAccessible):
		return oops.E(oops.CodeConflict, err, "the bound plugin repository is no longer accessible").LogWarn(ctx, s.logger)
	default:
		return oops.E(oops.CodeGatewayError, err, "prepare plugin repository").LogError(ctx, s.logger)
	}
}

type firstPublishAdmission struct {
	slots chan struct{}
	users int
}

// Dashboard and automated publishers can share a pool. Reserve capacity in
// that pool for the database work they do while holding project locks.
var firstPublishAdmissions = struct {
	sync.Mutex
	pools map[*pgxpool.Pool]*firstPublishAdmission
}{Mutex: sync.Mutex{}, pools: make(map[*pgxpool.Pool]*firstPublishAdmission)}

func admitFirstPublishSession(ctx context.Context, pool *pgxpool.Pool) (func(), error) {
	firstPublishAdmissions.Lock()
	admission := firstPublishAdmissions.pools[pool]
	if admission == nil {
		admission = &firstPublishAdmission{slots: make(chan struct{}, max(1, pool.Config().MaxConns/2)), users: 0}
		firstPublishAdmissions.pools[pool] = admission
	}
	admission.users++
	firstPublishAdmissions.Unlock()
	drop := func() {
		firstPublishAdmissions.Lock()
		defer firstPublishAdmissions.Unlock()
		admission.users--
		if admission.users == 0 {
			delete(firstPublishAdmissions.pools, pool)
		}
	}
	select {
	case admission.slots <- struct{}{}:
		return func() {
			<-admission.slots
			drop()
		}, nil
	case <-ctx.Done():
		drop()
		return nil, fmt.Errorf("wait for first publish connection capacity: %w", ctx.Err())
	}
}

// acquireProjectRepositoryLock waits without retaining a pool connection on
// same-project contention. It excludes staff migration and disconnected support
// edits until the initial package snapshot has been published and persisted.
func (s *Service) acquireProjectRepositoryLock(ctx context.Context, projectID uuid.UUID) (*pgxpool.Conn, func(), error) {
	lockCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		release, err := admitFirstPublishSession(lockCtx, s.db)
		if err != nil {
			return nil, nil, fmt.Errorf("admit first publish: %w", err)
		}
		conn, err := s.db.Acquire(lockCtx)
		if err != nil {
			release()
			return nil, nil, fmt.Errorf("acquire project repository connection: %w", err)
		}
		locked, err := repo.New(conn).TryLockPluginRepositoryBindingSession(lockCtx, projectID)
		if err != nil {
			s.closeRepositoryLockSession(ctx, conn)
			conn.Release()
			release()
			return nil, nil, fmt.Errorf("try repository binding lock: %w", err)
		}
		if locked {
			return conn, func() {
				defer release()
				s.releaseProjectRepositoryLock(ctx, conn, projectID)
			}, nil
		}
		conn.Release()
		release()
		select {
		case <-lockCtx.Done():
			return nil, nil, fmt.Errorf("wait for repository binding lock: %w", lockCtx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *Service) releaseProjectRepositoryLock(ctx context.Context, conn *pgxpool.Conn, projectID uuid.UUID) {
	defer conn.Release()
	if conn.Conn().IsClosed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if unlocked, err := repo.New(conn).UnlockPluginRepositoryBindingSession(ctx, projectID); err != nil || !unlocked {
		s.closeRepositoryLockSession(ctx, conn)
	}
}

// acquireRepositoryProvisioningSlot reuses the project lock's session and only
// serializes creation and binding, not the GitHub package push.
func (s *Service) acquireRepositoryProvisioningSlot(ctx context.Context, conn *pgxpool.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	q := repo.New(conn)
	for {
		locked, err := q.TryLockPluginRepositoryProvisioningSlot(ctx)
		if err != nil {
			s.closeRepositoryLockSession(ctx, conn)
			return fmt.Errorf("try repository provisioning slot: %w", err)
		}
		if locked {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for repository provisioning: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *Service) releaseRepositoryProvisioningSlot(ctx context.Context, conn *pgxpool.Conn) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	unlocked, err := repo.New(conn).UnlockPluginRepositoryProvisioningSlot(ctx)
	if err != nil || !unlocked {
		s.closeRepositoryLockSession(ctx, conn)
		if err != nil {
			return fmt.Errorf("unlock repository provisioning slot: %w", err)
		}
		return errors.New("repository provisioning slot was not held")
	}
	return nil
}

// A cancelled lock operation might have changed session state. Close the
// session so Release discards it rather than returning it to the pool.
func (s *Service) closeRepositoryLockSession(ctx context.Context, conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := conn.Conn().Close(ctx); err != nil {
		s.logger.ErrorContext(ctx, "close uncertain repository lock session", attr.SlogError(err))
	}
}

const (
	// maxRepositoryNameLen is GitHub's limit on a repository name.
	maxRepositoryNameLen = 100

	// maxRandomRepositoryNameAttempts bounds the fresh names tried after the
	// preferred and project-suffixed names are both taken. An interrupted
	// earlier attempt can occupy at most one extra name per retry, so a few
	// random names recover it without letting a misbehaving API loop.
	maxRandomRepositoryNameAttempts = 3

	// randomRepositoryNameSuffixBytes is the entropy of a random name suffix:
	// 8 bytes (16 hex characters) makes a collision with an existing name
	// negligible while keeping most of the readable preferred name.
	randomRepositoryNameSuffixBytes = 8

	// repositoryBindingEvidenceCreated is the audit evidence for a binding to
	// a repository this service created during a first publish.
	repositoryBindingEvidenceCreated = "Created by the first plugin publish; the repository ID comes from the confirmed create response."
)

// suffixRepositoryName appends suffix, truncating name so the result fits
// GitHub's name length limit.
func suffixRepositoryName(name, suffix string) string {
	return name[:min(len(name), maxRepositoryNameLen-len(suffix))] + suffix
}

// randomRepositoryNameSuffix returns a fresh suffix for a name that cannot be
// derived from the project because an earlier attempt already took it.
func randomRepositoryNameSuffix() (string, error) {
	b := make([]byte, randomRepositoryNameSuffixBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate repository name suffix: %w", err)
	}
	return "-" + hex.EncodeToString(b), nil
}

// repositoryNameHeldByActiveProject reports whether another active project's
// connection already records the name. GitHub may report such a name as free
// (the repository was deleted or renamed), but saving the connection would
// then fail on the connection's unique name after the repository is created.
func repositoryNameHeldByActiveProject(ctx context.Context, q *repo.Queries, projectID uuid.UUID, installationID int64, owner, name string) (bool, error) {
	holder, err := q.GetGitHubConnectionOwner(ctx, repo.GetGitHubConnectionOwnerParams{
		InstallationID: installationID,
		RepoOwner:      owner,
		RepoName:       name,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("look up repository name holder: %w", err)
	}
	return holder.ProjectID != projectID && !holder.ProjectDeleted, nil
}

// createProjectRepository creates a private repository under the first free
// name: the preferred name, the project-suffixed name, then a few random
// names. An interrupted earlier attempt may have created a repository under
// either derived name without recording it; such a repository is never
// adopted, only skipped. The returned ID always comes from a confirmed create.
func (s *Service) createProjectRepository(ctx context.Context, q *repo.Queries, projectID uuid.UUID, owner, preferred string) (int64, string, error) {
	installationID := s.github.InstallationID
	preferred = preferred[:min(len(preferred), maxRepositoryNameLen)]
	names := []string{preferred, suffixRepositoryName(preferred, "-"+projectID.String())}
	var lastErr error
	for attempt := 0; attempt < len(names)+maxRandomRepositoryNameAttempts; attempt++ {
		var name string
		if attempt < len(names) {
			name = names[attempt]
		} else {
			suffix, err := randomRepositoryNameSuffix()
			if err != nil {
				return 0, "", err
			}
			name = suffixRepositoryName(preferred, suffix)
		}

		held, err := repositoryNameHeldByActiveProject(ctx, q, projectID, installationID, owner, name)
		if err != nil {
			return 0, "", err
		}
		if held {
			lastErr = fmt.Errorf("%w: %s/%s is recorded by another project", ErrGitHubRepoConflict, owner, name)
			continue
		}

		id, err := s.github.Client.CreatePrivateRepository(ctx, installationID, owner, name)
		if err == nil {
			return id, name, nil
		}
		if !errors.Is(err, ghclient.ErrRepositoryNameTaken) {
			return 0, "", fmt.Errorf("create private repository: %w", err)
		}
		lastErr = err
	}
	return 0, "", fmt.Errorf("create private repository: no free name: %w", lastErr)
}

func (s *Service) provisionProjectRepository(ctx context.Context, projectID uuid.UUID, owner, name string, provision repositoryProvisioning) (_ repo.PluginRepositoryBinding, retErr error) {
	conn := provision.Conn
	q := repo.New(conn)
	readCtx, cancelRead := context.WithTimeout(ctx, 5*time.Second)
	defer cancelRead()
	binding, err := q.GetPluginRepositoryBinding(readCtx, projectID)
	if err == nil {
		return binding, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return repo.PluginRepositoryBinding{}, fmt.Errorf("recheck repository binding: %w", err)
	}

	// The initial read of the connection may have preceded a concurrent write.
	if _, err := q.GetGitHubConnection(readCtx, projectID); err == nil {
		return repo.PluginRepositoryBinding{}, fmt.Errorf("%w: no verified repository binding", ErrGitHubRepoConflict)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return repo.PluginRepositoryBinding{}, fmt.Errorf("recheck repository connection: %w", err)
	}

	cancelRead()

	if err := s.acquireRepositoryProvisioningSlot(ctx, conn); err != nil {
		return repo.PluginRepositoryBinding{}, err
	}
	defer func() {
		if err := s.releaseRepositoryProvisioningSlot(ctx, conn); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()

	// Once a create starts, finish saving the binding if the caller leaves.
	// Reserve a separate write budget so an HTTP response just before the
	// create deadline still has time to be recorded.
	createCtx, cancelCreate := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancelCreate()
	installationID := s.github.InstallationID
	id, name, err := s.createProjectRepository(createCtx, q, projectID, owner, name)
	if err != nil {
		return repo.PluginRepositoryBinding{}, err
	}
	writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelWrite()
	params := repo.InsertPluginRepositoryBindingParams{
		ProjectID:      projectID,
		InstallationID: installationID,
		RepositoryID:   id,
		RepoOwner:      owner,
		RepoName:       name,
	}
	if err := s.recordCreatedRepositoryBinding(writeCtx, conn, params, provision); err != nil {
		return repo.PluginRepositoryBinding{}, err
	}
	binding, err = q.GetPluginRepositoryBinding(writeCtx, projectID)
	if err != nil {
		return repo.PluginRepositoryBinding{}, fmt.Errorf("read new repository binding: %w", err)
	}
	return binding, nil
}

// recordCreatedRepositoryBinding writes the binding and its audit row in one
// transaction on the provisioning session, which keeps holding its advisory
// locks across the commit.
func (s *Service) recordCreatedRepositoryBinding(ctx context.Context, conn *pgxpool.Conn, params repo.InsertPluginRepositoryBindingParams, provision repositoryProvisioning) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin repository binding: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	// No upsert: neither a retry nor a concurrent publish may replace a binding.
	if err := repo.New(tx).InsertPluginRepositoryBinding(ctx, params); err != nil {
		return fmt.Errorf("record new repository identity: %w", err)
	}
	if err := s.audit.LogPluginRepositoryBinding(ctx, tx, audit.LogPluginRepositoryBindingEvent{
		OrganizationID:   provision.OrganizationID,
		ProjectID:        params.ProjectID,
		Actor:            provision.Actor.Principal,
		ActorDisplayName: provision.Actor.DisplayName,
		RepositoryID:     strconv.FormatInt(params.RepositoryID, 10),
		InstallationID:   strconv.FormatInt(params.InstallationID, 10),
		RepositoryOwner:  params.RepoOwner,
		RepositoryName:   params.RepoName,
		Evidence:         repositoryBindingEvidenceCreated,
		Reprovisioned:    false,
		Previous:         nil,
	}); err != nil {
		return fmt.Errorf("record repository binding audit: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit repository binding: %w", err)
	}
	return nil
}

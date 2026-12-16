package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
	"github.com/speakeasy-api/gram/server/internal/urls"
)

const apiBase = "https://api.github.com"

// ErrRepoNotFound from ForRepository means the bound repository is missing or
// invisible to the scoped credential. From GetRepoFiles it can also mean the
// requested branch has not been pushed yet.
var ErrRepoNotFound = errors.New("github repo or branch not found")

// ErrRepositoryConflict indicates that a repository name is already taken or
// no longer identifies the expected private repository.
var ErrRepositoryConflict = errors.New("github repository conflict")

// ErrRepositoryNameTaken is the specific conflict GitHub reports when a
// requested name is already in use. Other conflicts must not trigger a retry
// under a different name.
var ErrRepositoryNameTaken = fmt.Errorf("%w: name already exists", ErrRepositoryConflict)

// ErrRepositoryNotAccessible means GitHub refused to mint an installation
// token scoped to the requested repository ID because the installation cannot
// see that repository: it was deleted, transferred out of the installation, or
// the ID is wrong. Callers can treat it as "not found" rather than an outage.
var ErrRepositoryNotAccessible = errors.New("github repository not accessible to installation")

// ErrServerError means GitHub answered an installation token request or a
// ForRepository identity check with a 5xx status: the failure is on GitHub's
// side, not in the request, the credential or the repository. Other calls do
// not return it. It needs an HTTP client that does not retry 5xx answers
// itself, since a retrying client reports them as a different error.
var ErrServerError = errors.New("github server error")

// ErrFileNotFound is returned by GetFileContent when the repository, branch,
// or file path does not exist, so callers can treat an absent file as a
// normal condition rather than an error.
var ErrFileNotFound = errors.New("github file not found")

// validGitHubUsername matches GitHub's username rules: 1-39 chars, starting
// with an alphanumeric, alphanumeric or hyphen thereafter. Enforced before
// using the value in URL construction to prevent path traversal via
// url.JoinPath, which resolves ../ segments in path elements.
var validGitHubUsername = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}$`)

// maxErrBodyLen limits how much of a GitHub API error response is included
// in error messages to avoid leaking sensitive details into logs.
const maxErrBodyLen = 256

func truncatedBody(resp *http.Response) string {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBodyLen+1))
	return truncateErrorBody(body)
}

func truncateErrorBody(body []byte) string {
	s := string(body)
	if len(s) > maxErrBodyLen {
		s = s[:maxErrBodyLen] + "..."
	}
	return s
}

var validRepositoryName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,100}$`)

func validRepository(owner, name string) bool {
	return validGitHubUsername.MatchString(owner) && validRepositoryName.MatchString(name) && name != "." && name != ".."
}

// CreatePrivateRepository creates a new private repository and returns its
// immutable ID. An existing repository is never accepted as a successful create.
func (c *Client) CreatePrivateRepository(ctx context.Context, installationID int64, org, name string) (int64, error) {
	if installationID <= 0 || !validRepository(org, name) {
		return 0, fmt.Errorf("create private repository: invalid installation or repository name")
	}
	payload := map[string]any{
		"name":          name,
		"private":       true,
		"auto_init":     true,
		"description":   "Plugin packages managed by Speakeasy",
		"has_issues":    false,
		"has_wiki":      false,
		"has_downloads": false,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("marshal create repo: %w", err)
	}

	createURL, err := urls.JoinPath(apiBase, "orgs", org, "repos")
	if err != nil {
		return 0, fmt.Errorf("build create repo url: %w", err)
	}
	resp, err := c.doAPIWithClient(ctx, withoutRedirects(c.httpClient), installationID, http.MethodPost, createURL.String(), bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("create repo: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })
	switch {
	case resp.StatusCode == http.StatusCreated:
		return decodePrivateRepository(resp.Body, org, name)
	case resp.StatusCode == http.StatusUnprocessableEntity:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		if isRepositoryNameTaken(bytes.NewReader(body)) {
			return 0, fmt.Errorf("create repo: %w", ErrRepositoryNameTaken)
		}
		return 0, fmt.Errorf("create repo: status %d: %s", resp.StatusCode, truncateErrorBody(body))
	case isRedirect(resp.StatusCode):
		return 0, fmt.Errorf("create repo: %w: unexpected redirect (status %d)", ErrRepositoryConflict, resp.StatusCode)
	default:
		return 0, fmt.Errorf("create repo: status %d: %s", resp.StatusCode, truncatedBody(resp))
	}
}

func isRepositoryNameTaken(body io.Reader) bool {
	var validation struct {
		Errors []struct {
			Resource string `json:"resource"`
			Field    string `json:"field"`
			Code     string `json:"code"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(body).Decode(&validation); err != nil {
		return false
	}
	for _, issue := range validation.Errors {
		if issue.Resource != "Repository" || issue.Field != "name" {
			continue
		}
		if issue.Code == "already_exists" || (issue.Code == "custom" && issue.Message == "name already exists on this account") {
			return true
		}
	}
	return false
}

// ForRepository verifies the private repository's ID, name and visibility
// on every call. The token may be cached, but the identity check must never be.
// Use the returned client for immediate operations on that repository.
func (c *Client) ForRepository(ctx context.Context, installationID, repositoryID int64, owner, name string) (*Client, error) {
	if c.repository != nil {
		return nil, fmt.Errorf("scope repository: client is already scoped")
	}
	if installationID <= 0 || repositoryID <= 0 || !validRepository(owner, name) {
		return nil, fmt.Errorf("scope repository: invalid installation, repository ID, or repository name")
	}
	key := installationTokenKey{installationID: installationID, repositoryID: repositoryID, scope: "", fullName: ""}

	repoPath := "/repos/" + owner + "/" + name
	scoped := &Client{appID: 0, privateKey: nil, mu: sync.Mutex{}, tokens: nil, tokenFlight: singleflight.Group{},
		httpClient: withoutRedirects(c.httpClient),
		tracer:     c.tracer,
		repository: &repositoryScope{
			installationID: installationID,
			path:           strings.ToLower(repoPath),
			token: func(ctx context.Context) (string, error) {
				return c.cachedInstallationToken(ctx, key)
			},
		},
	}
	resp, err := scoped.doAPI(ctx, installationID, http.MethodGet, apiBase+repoPath, nil)
	if err != nil {
		return nil, fmt.Errorf("verify private repository: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("verify private repository: %w", ErrRepoNotFound)
	}
	if resp.StatusCode >= http.StatusInternalServerError {
		return nil, fmt.Errorf("verify private repository: %w: status %d", ErrServerError, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("verify private repository: status %d", resp.StatusCode)
	}
	id, err := decodePrivateRepository(resp.Body, owner, name)
	if err != nil {
		return nil, fmt.Errorf("verify private repository: %w", err)
	}
	if id != repositoryID {
		return nil, fmt.Errorf("verify private repository: %w: unexpected repository ID", ErrRepositoryConflict)
	}
	return scoped, nil
}

func decodePrivateRepository(body io.Reader, owner, name string) (int64, error) {
	var repo struct {
		ID         int64  `json:"id"`
		FullName   string `json:"full_name"`
		Private    bool   `json:"private"`
		Visibility string `json:"visibility"`
	}
	if err := json.NewDecoder(body).Decode(&repo); err != nil {
		return 0, fmt.Errorf("decode private repository: %w", err)
	}
	// GitHub repository and owner names are case-insensitive.
	if repo.ID <= 0 || !repo.Private || repo.Visibility != "private" ||
		!strings.EqualFold(repo.FullName, owner+"/"+name) {
		return 0, fmt.Errorf("%w: invalid identity or visibility for private repository", ErrRepositoryConflict)
	}
	return repo.ID, nil
}

// AddCollaborator invites a GitHub user as a collaborator on the repo with
// the given permission level ("pull", "push", or "admin").
func (c *Client) AddCollaborator(ctx context.Context, installationID int64, owner, repo, username, permission string) error {
	if !validGitHubUsername.MatchString(username) {
		return fmt.Errorf("add collaborator: invalid username")
	}

	payload := map[string]any{
		"permission": permission,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal add collaborator: %w", err)
	}

	reqURL, err := urls.JoinPath(apiBase, "repos", owner, repo, "collaborators", username)
	if err != nil {
		return fmt.Errorf("add collaborator: %w", err)
	}
	resp, err := c.doAPI(ctx, installationID, http.MethodPut, reqURL.String(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("add collaborator: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	// 201 = invite sent, 204 = already a collaborator
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("add collaborator: status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	return nil
}

// HasDirectCollaborator reports whether the repo has at least one directly
// added collaborator — i.e. someone explicitly invited via AddCollaborator,
// as opposed to access granted implicitly through org membership or team
// permissions. AddCollaborator's PUT typically creates a *pending*
// invitation rather than an accepted collaborator (GitHub requires the
// invitee to accept), and pending invitations don't show up in the
// collaborators list at all — only in the separate invitations list — so
// both are checked. per_page=1 on each keeps the requests cheap since only
// presence/absence is needed.
func (c *Client) HasDirectCollaborator(ctx context.Context, installationID int64, owner, repo string) (bool, error) {
	hasInvitation, err := c.hasPendingInvitation(ctx, installationID, owner, repo)
	if err != nil {
		return false, err
	}
	if hasInvitation {
		return true, nil
	}

	return c.hasAcceptedDirectCollaborator(ctx, installationID, owner, repo)
}

func (c *Client) hasPendingInvitation(ctx context.Context, installationID int64, owner, repo string) (bool, error) {
	reqURL, err := urls.JoinPath(apiBase, "repos", owner, repo, "invitations")
	if err != nil {
		return false, fmt.Errorf("list invitations: %w", err)
	}
	reqURL.RawQuery = url.Values{"per_page": {"1"}}.Encode()

	resp, err := c.doAPI(ctx, installationID, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return false, fmt.Errorf("list invitations: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("list invitations: status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var invitations []struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&invitations); err != nil {
		return false, fmt.Errorf("decode invitations: %w", err)
	}

	return len(invitations) > 0, nil
}

func (c *Client) hasAcceptedDirectCollaborator(ctx context.Context, installationID int64, owner, repo string) (bool, error) {
	reqURL, err := urls.JoinPath(apiBase, "repos", owner, repo, "collaborators")
	if err != nil {
		return false, fmt.Errorf("list collaborators: %w", err)
	}
	reqURL.RawQuery = url.Values{"affiliation": {"direct"}, "per_page": {"1"}}.Encode()

	resp, err := c.doAPI(ctx, installationID, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return false, fmt.Errorf("list collaborators: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("list collaborators: status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var collaborators []struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&collaborators); err != nil {
		return false, fmt.Errorf("decode collaborators: %w", err)
	}

	return len(collaborators) > 0, nil
}

// PushFiles atomically commits a set of files to the given repository branch
// using the Git Trees API.
func (c *Client) PushFiles(ctx context.Context, installationID int64, owner, repo, branch, commitMsg string, files map[string][]byte) (string, error) {
	headSHA, err := c.getRef(ctx, installationID, owner, repo, branch)
	if err != nil {
		return "", fmt.Errorf("get ref: %w", err)
	}

	treeSHA, err := c.createTree(ctx, installationID, owner, repo, files)
	if err != nil {
		return "", fmt.Errorf("create tree: %w", err)
	}

	newCommitSHA, err := c.createCommit(ctx, installationID, owner, repo, commitMsg, treeSHA, headSHA)
	if err != nil {
		return "", fmt.Errorf("create commit: %w", err)
	}

	if err := c.updateRef(ctx, installationID, owner, repo, branch, newCommitSHA); err != nil {
		return "", fmt.Errorf("update ref: %w", err)
	}

	return newCommitSHA, nil
}

// repoFileFetchConcurrency bounds the parallel blob fetches in GetRepoFiles.
// A publish is otherwise one sequential round trip per file, and GitHub's
// secondary rate limits penalize bursts of concurrent requests, so keep this
// modest.
const repoFileFetchConcurrency = 8

// GetRepoFiles returns the files on the given branch as a path->content map,
// using the Git Trees API (recursive) plus one blob fetch per file. When
// include is non-nil only paths it accepts are fetched and returned. Returns
// ErrRepoNotFound if the repo or branch does not exist yet. The publish path
// uses this to carry an unchanged plugin component (hooks or MCP) verbatim from
// the existing repo into a fresh push, so publishing one component leaves the
// other's files — including their embedded API keys — untouched.
func (c *Client) GetRepoFiles(ctx context.Context, installationID int64, owner, repo, branch string, include func(path string) bool) (map[string][]byte, error) {
	branchSegments, err := urls.SplitRelativePath(branch)
	if err != nil {
		return nil, fmt.Errorf("get tree: %w", err)
	}
	segments := make([]string, 0, 5+len(branchSegments))
	segments = append(segments, "repos", owner, repo, "git", "trees")
	segments = append(segments, branchSegments...)
	treeURL, err := urls.JoinPath(apiBase, segments...)
	if err != nil {
		return nil, fmt.Errorf("get tree: %w", err)
	}
	treeURL.RawQuery = url.Values{"recursive": {"1"}}.Encode()
	resp, err := c.doAPI(ctx, installationID, http.MethodGet, treeURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("get tree: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict {
		// 404: repo/branch absent. 409: repo exists but is empty (no commits on
		// the branch yet). Both mean "nothing published to carry forward".
		return nil, ErrRepoNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get tree: status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var tree struct {
		Entries []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
		Truncated bool `json:"truncated"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode tree: %w", err)
	}
	if tree.Truncated {
		// Our plugin repos are far below GitHub's recursive listing limits;
		// a truncated response would silently drop files and corrupt a carry.
		return nil, fmt.Errorf("get tree: response truncated (repo too large)")
	}

	var (
		mu    sync.Mutex
		files = make(map[string][]byte, len(tree.Entries))
	)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(repoFileFetchConcurrency)
	for _, entry := range tree.Entries {
		if entry.Type != "blob" || (include != nil && !include(entry.Path)) {
			continue
		}
		g.Go(func() error {
			content, err := c.getBlob(gctx, installationID, owner, repo, entry.SHA)
			if err != nil {
				return fmt.Errorf("get blob %s: %w", entry.Path, err)
			}
			mu.Lock()
			files[entry.Path] = content
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, fmt.Errorf("get repo files: %w", err)
	}

	return files, nil
}

// GetFileContent returns the raw content of a single file on the given branch
// via the Contents API — one API call, unlike GetRepoFiles' full-tree walk, so
// it is cheap enough for read paths that only need one known file. Returns
// ErrFileNotFound when the repo, branch, or path does not exist.
func (c *Client) GetFileContent(ctx context.Context, installationID int64, owner, repo, branch, filePath string) ([]byte, error) {
	fileSegments, err := urls.SplitRelativePath(filePath)
	if err != nil {
		return nil, fmt.Errorf("get file content: %w", err)
	}
	segments := make([]string, 0, 4+len(fileSegments))
	segments = append(segments, "repos", owner, repo, "contents")
	segments = append(segments, fileSegments...)
	fileURL, err := urls.JoinPath(apiBase, segments...)
	if err != nil {
		return nil, fmt.Errorf("get file content: %w", err)
	}
	fileURL.RawQuery = url.Values{"ref": {branch}}.Encode()
	resp, err := c.doAPI(ctx, installationID, http.MethodGet, fileURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("get file content: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrFileNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get file content: status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&file); err != nil {
		return nil, fmt.Errorf("decode file content: %w", err)
	}
	if file.Encoding != "base64" {
		return nil, fmt.Errorf("unexpected file content encoding %q", file.Encoding)
	}
	// Like the Blobs API, the Contents API wraps base64 content with newlines,
	// which the standard decoder rejects; strip them before decoding.
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("decode base64 file content: %w", err)
	}
	return decoded, nil
}

func (c *Client) getBlob(ctx context.Context, installationID int64, owner, repo, sha string) ([]byte, error) {
	blobURL, err := urls.JoinPath(apiBase, "repos", owner, repo, "git", "blobs", sha)
	if err != nil {
		return nil, fmt.Errorf("build blob url: %w", err)
	}
	resp, err := c.doAPI(ctx, installationID, http.MethodGet, blobURL.String(), nil)
	if err != nil {
		return nil, err
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var blob struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&blob); err != nil {
		return nil, fmt.Errorf("decode blob: %w", err)
	}
	if blob.Encoding != "base64" {
		return nil, fmt.Errorf("unexpected blob encoding %q", blob.Encoding)
	}
	// The Blobs API wraps base64 content at column 76 with newlines, which the
	// standard decoder rejects; strip them before decoding.
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(blob.Content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("decode base64 blob: %w", err)
	}
	return decoded, nil
}

func (c *Client) getRef(ctx context.Context, installationID int64, owner, repo, branch string) (string, error) {
	branchSegments, err := urls.SplitRelativePath(branch)
	if err != nil {
		return "", fmt.Errorf("build ref url: %w", err)
	}
	segments := make([]string, 0, 6+len(branchSegments))
	segments = append(segments, "repos", owner, repo, "git", "ref", "heads")
	segments = append(segments, branchSegments...)
	reqURL, err := urls.JoinPath(apiBase, segments...)
	if err != nil {
		return "", fmt.Errorf("build ref url: %w", err)
	}
	resp, err := c.doAPI(ctx, installationID, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return "", err
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var result struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode ref: %w", err)
	}
	return result.Object.SHA, nil
}

// uploadTracer uses the explicitly configured provider even without a local
// parent span. The parent-provider fallback supports lightweight test clients.
func (c *Client) uploadTracer(ctx context.Context) trace.Tracer {
	if c.tracer != nil {
		return c.tracer
	}
	return trace.SpanFromContext(ctx).TracerProvider().Tracer("github.com/speakeasy-api/gram/server/internal/thirdparty/github")
}

// errTreeTimeout identifies GitHub's expensive inline-tree timeout, not other
// 422 responses such as invalid paths. Only this failure enables a blob fallback.
var errTreeTimeout = errors.New("GitHub tree creation timed out")

func (c *Client) createTree(ctx context.Context, installationID int64, owner, repo string, files map[string][]byte) (string, error) {
	sha, err := c.createTreeAttempt(ctx, installationID, owner, repo, files, false)
	if !errors.Is(err, errTreeTimeout) {
		return sha, err
	}
	return c.createTreeAttempt(ctx, installationID, owner, repo, files, true)
}

func (c *Client) createTreeAttempt(ctx context.Context, installationID int64, owner, repo string, files map[string][]byte, blobsOnly bool) (string, error) {
	ctx, span := c.uploadTracer(ctx).Start(ctx, "github.create_tree")
	started := time.Now()
	defer span.End()
	defer func() {
		span.SetAttributes(attribute.Int64("github.upload.duration_ms", time.Since(started).Milliseconds()))
	}()

	paths := make([]string, 0, len(files))
	var totalBytes, largestFile int64
	for path, content := range files {
		paths = append(paths, path)
		totalBytes += int64(len(content))
		largestFile = max(largestFile, int64(len(content)))
	}
	slices.Sort(paths)
	span.SetAttributes(
		attribute.Int("github.upload.file_count", len(files)),
		attribute.Int64("github.upload.total_bytes", totalBytes),
		attribute.Int64("github.upload.largest_file_bytes", largestFile),
	)

	strategy := "inline"
	if blobsOnly {
		strategy = "blobs"
	}
	span.SetAttributes(attribute.String("github.upload.strategy", strategy))
	// Keep the usual one-tree request for text. On GitHub's inline-tree timeout,
	// move all contents to blobs so tree creation only has to process SHAs.
	// Bound upload concurrency; a fallback is attempted only once per call.
	layout := skilltree.NewPackageLayout(files)
	treeEntries := make([]map[string]string, len(paths))
	group, blobCtx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, path := range paths {
		group.Go(func() error {
			if err := blobCtx.Err(); err != nil {
				return fmt.Errorf("blob upload canceled: %w", err)
			}
			mode := "100644"
			if layout.IsExecutable(path) {
				mode = "100755"
			}
			entry := map[string]string{"path": path, "mode": mode, "type": "blob"}
			if !blobsOnly && utf8.Valid(files[path]) {
				entry["content"] = string(files[path])
			} else {
				sha, err := c.createBlob(blobCtx, installationID, owner, repo, files[path])
				if err != nil {
					return fmt.Errorf("create blob for %q: %w", path, err)
				}
				entry["sha"] = sha
			}
			treeEntries[i] = entry
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		span.SetStatus(codes.Error, "blob upload failed")
		return "", fmt.Errorf("upload blobs: %w", err)
	}

	// Omit base_tree to build a clean tree from scratch. This ensures
	// deleted plugins are removed rather than orphaned in the repo.
	payload := map[string]any{
		"tree": treeEntries,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		span.SetStatus(codes.Error, "encode GitHub request failed")
		return "", fmt.Errorf("marshal tree: %w", err)
	}

	span.SetAttributes(attribute.Int("github.upload.request_bytes", len(body)))
	reqURL, err := urls.JoinPath(apiBase, "repos", owner, repo, "git", "trees")
	if err != nil {
		span.SetStatus(codes.Error, "invalid GitHub request path")
		return "", fmt.Errorf("build tree url: %w", err)
	}
	resp, err := c.doAPI(ctx, installationID, http.MethodPost, reqURL.String(), bytes.NewReader(body))
	if err != nil {
		span.SetStatus(codes.Error, "GitHub request failed")
		return "", err
	}
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusCreated {
		span.SetStatus(codes.Error, "GitHub rejected upload")
		body := truncatedBody(resp)
		if resp.StatusCode == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(body), "your request timed out") {
			return "", fmt.Errorf("%w: status %d: %s", errTreeTimeout, resp.StatusCode, body)
		}
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, body)
	}

	var result struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		span.SetStatus(codes.Error, "invalid GitHub response")
		return "", fmt.Errorf("decode tree: %w", err)
	}
	return result.SHA, nil
}

// createBlob uploads content as a base64 blob and returns its SHA.
func (c *Client) createBlob(ctx context.Context, installationID int64, owner, repo string, content []byte) (string, error) {
	ctx, span := c.uploadTracer(ctx).Start(ctx, "github.create_blob")
	defer span.End()
	started := time.Now()
	defer func() {
		span.SetAttributes(attribute.Int64("github.upload.duration_ms", time.Since(started).Milliseconds()))
	}()
	span.SetAttributes(attribute.Int("github.upload.content_bytes", len(content)))
	body, err := json.Marshal(map[string]string{
		"content":  base64.StdEncoding.EncodeToString(content),
		"encoding": "base64",
	})
	if err != nil {
		span.SetStatus(codes.Error, "encode GitHub request failed")
		return "", fmt.Errorf("marshal blob: %w", err)
	}

	span.SetAttributes(attribute.Int("github.upload.request_bytes", len(body)))
	reqURL, err := urls.JoinPath(apiBase, "repos", owner, repo, "git", "blobs")
	if err != nil {
		span.SetStatus(codes.Error, "invalid GitHub request path")
		return "", fmt.Errorf("build create blob url: %w", err)
	}
	resp, err := c.doAPI(ctx, installationID, http.MethodPost, reqURL.String(), bytes.NewReader(body))
	if err != nil {
		span.SetStatus(codes.Error, "GitHub request failed")
		return "", err
	}
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusCreated {
		span.SetStatus(codes.Error, "GitHub rejected upload")
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var result struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		span.SetStatus(codes.Error, "invalid GitHub response")
		return "", fmt.Errorf("decode blob: %w", err)
	}
	return result.SHA, nil
}

func (c *Client) createCommit(ctx context.Context, installationID int64, owner, repo, message, treeSHA, parentSHA string) (string, error) {
	payload := map[string]any{
		"message": message,
		"tree":    treeSHA,
		"parents": []string{parentSHA},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal commit: %w", err)
	}

	reqURL, err := urls.JoinPath(apiBase, "repos", owner, repo, "git", "commits")
	if err != nil {
		return "", fmt.Errorf("build commit url: %w", err)
	}
	resp, err := c.doAPI(ctx, installationID, http.MethodPost, reqURL.String(), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	var result struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode commit: %w", err)
	}
	return result.SHA, nil
}

func (c *Client) updateRef(ctx context.Context, installationID int64, owner, repo, branch, commitSHA string) error {
	// force: true is required because we build clean trees (no base_tree)
	// which Git may see as non-fast-forward. Safe because each project gets
	// its own repo that Speakeasy fully manages.
	payload := map[string]any{
		"sha":   commitSHA,
		"force": true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal ref update: %w", err)
	}

	branchSegments, err := urls.SplitRelativePath(branch)
	if err != nil {
		return fmt.Errorf("build update ref url: %w", err)
	}
	segments := make([]string, 0, 6+len(branchSegments))
	segments = append(segments, "repos", owner, repo, "git", "refs", "heads")
	segments = append(segments, branchSegments...)
	reqURL, err := urls.JoinPath(apiBase, segments...)
	if err != nil {
		return fmt.Errorf("build update ref url: %w", err)
	}
	resp, err := c.doAPI(ctx, installationID, http.MethodPatch, reqURL.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d: %s", resp.StatusCode, truncatedBody(resp))
	}

	return nil
}

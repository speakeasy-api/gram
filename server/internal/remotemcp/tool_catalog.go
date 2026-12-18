package remotemcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tooldisposition"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

const (
	// toolCatalogRefreshCooldown is the minimum gap between upstream listings for
	// one caller on one server. A caller can invent unlimited tool names, so the
	// bound can't be per name. Long enough to cap that traffic at about one
	// listing a minute; a tool the upstream just added waits at most this long,
	// and any tools/list records it sooner.
	toolCatalogRefreshCooldown = time.Minute

	// toolCatalogRefreshTimeout bounds one upstream listing and catalog write,
	// across every page. It is the time a tools/call can wait on a missing tool.
	toolCatalogRefreshTimeout = 30 * time.Second

	// toolCatalogRefreshStripes is the size of the fixed cooldown table, which
	// keeps memory bounded however many callers and servers there are. A
	// collision only delays a lookup by up to one cooldown.
	toolCatalogRefreshStripes = 1024
)

// toolCatalogRefreshes limits upstream listings triggered by tools/call. One
// instance is shared by every proxy a manager builds, so limits hold per process.
type toolCatalogRefreshes struct {
	flights     singleflight.Group
	lastStarted [toolCatalogRefreshStripes]atomic.Pointer[toolCatalogRefreshClaim]
	now         func() time.Time
}

// toolCatalogRefreshClaim is the refresh that holds a stripe's cooldown.
type toolCatalogRefreshClaim struct {
	// key is the refresh key that started it.
	key string

	// started is when it started, in Unix nanoseconds.
	started int64

	// failed reports whether the refresh that claimed this stripe returned an
	// error. Callers arriving during the cooldown use this to distinguish a
	// failed lookup from a successful listing that omitted the tool.
	failed atomic.Bool
}

// toolCatalogRefresh is what run did about a refresh.
type toolCatalogRefresh string

const (
	// toolCatalogListed means the upstream was listed for this call.
	toolCatalogListed toolCatalogRefresh = "listed"

	// toolCatalogListedRecently means this key listed the upstream within the
	// cooldown, so the catalog already holds what that listing returned.
	toolCatalogListedRecently toolCatalogRefresh = "listed_recently"

	// toolCatalogRefreshFailedRecently means this key attempted a refresh within
	// the cooldown and that attempt failed.
	toolCatalogRefreshFailedRecently toolCatalogRefresh = "refresh_failed_recently"

	// toolCatalogLookupSkipped means another key holds the stripe's cooldown, so
	// the upstream was not asked for this key.
	toolCatalogLookupSkipped toolCatalogRefresh = "lookup_skipped"
)

func newToolCatalogRefreshes() *toolCatalogRefreshes {
	return &toolCatalogRefreshes{
		flights:     singleflight.Group{},
		lastStarted: [toolCatalogRefreshStripes]atomic.Pointer[toolCatalogRefreshClaim]{},
		now:         time.Now,
	}
}

// run calls refresh unless the key's stripe started one within the cooldown,
// sharing one call between concurrent callers, and reports what it did. A
// skipped refresh is not an error: the caller rereads the catalog either way.
// Both successful and failed refreshes hold the cooldown so a failing upstream
// cannot be polled continuously; sharing limits concurrent calls for the same
// key to one attempt at a time. refresh runs detached from ctx's cancellation
// because other callers may be waiting on it.
func (r *toolCatalogRefreshes) run(ctx context.Context, key string, refresh func(context.Context) error) (toolCatalogRefresh, error) {
	results := r.flights.DoChan(key, func() (any, error) {
		stripe := r.stripe(key)
		claimed, outcome := r.claim(stripe, key)
		if claimed == nil {
			return outcome, nil
		}

		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), toolCatalogRefreshTimeout)
		defer cancel()

		err := refresh(refreshCtx)
		if err != nil {
			claimed.failed.Store(true)
		}
		return outcome, err
	})

	select {
	case <-ctx.Done():
		return "", fmt.Errorf("wait for tool catalog refresh: %w", ctx.Err())
	case result := <-results:
		outcome, _ := result.Val.(toolCatalogRefresh)
		return outcome, result.Err
	}
}

func (r *toolCatalogRefreshes) stripe(key string) *atomic.Pointer[toolCatalogRefreshClaim] {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(key))
	return &r.lastStarted[hash.Sum32()%toolCatalogRefreshStripes]
}

// claim starts a cooldown for key when stripe is outside one and returns it;
// otherwise it returns nil and says whose cooldown holds the stripe.
func (r *toolCatalogRefreshes) claim(stripe *atomic.Pointer[toolCatalogRefreshClaim], key string) (*toolCatalogRefreshClaim, toolCatalogRefresh) {
	now := r.now().UnixNano()
	last := stripe.Load()
	if last != nil && now-last.started < int64(toolCatalogRefreshCooldown) {
		if last.key == key {
			if last.failed.Load() {
				return nil, toolCatalogRefreshFailedRecently
			}
			return nil, toolCatalogListedRecently
		}
		return nil, toolCatalogLookupSkipped
	}
	//nolint:exhaustruct_v5 // atomic.Bool must retain its zero value.
	claimed := &toolCatalogRefreshClaim{key: key, started: now}
	if !stripe.CompareAndSwap(last, claimed) {
		// Calls for one key share a flight, so the winner is another key.
		return nil, toolCatalogLookupSkipped
	}
	return claimed, toolCatalogListed
}

// errToolNotOnUpstream refuses a call for a tool neither the catalog nor the
// upstream's listing knows about, or, when another key's cooldown holds the
// stripe, a tool the catalog lacks, counted on
// mcp.tool_catalog.lookup_skipped.
var errToolNotOnUpstream = &proxy.RejectError{
	Code:    proxy.RejectCodeInvalidParams,
	Message: "this tool isn't available on this MCP server",
	Data:    nil,
}

// errToolCatalogRefreshUnavailable refuses a call for an unrecorded tool while
// the caller's refresh stripe is inside the cooldown of a failed listing.
var errToolCatalogRefreshUnavailable = &proxy.RejectError{
	Code:    proxy.RejectCodeInternalError,
	Message: "tool catalog refresh is temporarily unavailable; retry after the cooldown",
	Data:    nil,
}

// toolCatalogSync keeps a server's tool catalog current for enforcement: rules
// read from the catalog, and tools it is missing are recorded from the upstream
// before those rules run. Writes only add tools, so annotations are whatever the
// first listing to include a tool declared, whichever account made it.
type toolCatalogSync struct {
	store          ToolCatalogStore
	refreshes      *toolCatalogRefreshes
	organizationID string
	mcpServerID    string
	projectID      string
	backend        tooldisposition.ExpectedBackend

	// metrics counts refusals the upstream was not asked about; nil counts nothing.
	metrics *ProxyMetrics

	// listUpstream returns the upstream's whole unfiltered tool list using the
	// credentials of the given request.
	listUpstream func(context.Context, *http.Request) ([]*mcp.Tool, error)
	// listSession verifies the tool in the execution session, never in the
	// detached discovery session used to seed missing catalog entries.
	listSession func(context.Context, *http.Request) ([]*mcp.Tool, error)
}

// callDisposition returns the disposition to enforce for a tools/call, recording
// the tool from the upstream first when the catalog has no entry for it. Any
// failure is returned, because enforcing with an empty disposition would let the
// call past rules that match on it.
func (c *toolCatalogSync) callDisposition(ctx context.Context, call *proxy.ToolsCallRequest) (string, error) {
	// Catalog names are stored trimmed, so a padded spelling can't read as a
	// different tool from the one a rule covers.
	name := strings.TrimSpace(call.Params.Name)

	catalog, err := c.store.ToolCatalog(ctx, c.mcpServerID, c.projectID)
	if err != nil {
		return "", fmt.Errorf("read tool catalog: %w", err)
	}
	if disposition, recorded := catalog[name]; recorded {
		return disposition, nil
	}

	if call.UserRequest == nil || call.UserRequest.UserHTTPRequest == nil {
		return "", errors.New("list upstream tools: call carries no HTTP request")
	}
	// Cloned because the shared refresh can outlive this request's handler.
	userRequest := call.UserRequest.UserHTTPRequest.Clone(context.WithoutCancel(ctx))

	refreshKey := toolCatalogRefreshKey(ctx, c.mcpServerID, c.backend.SourceID())

	outcome, err := c.refreshes.run(ctx, refreshKey, func(refreshCtx context.Context) error {
		tools, err := c.listUpstream(refreshCtx, userRequest)
		if err != nil {
			return fmt.Errorf("list upstream tools: %w", err)
		}
		if err := c.store.RecordMissingTools(refreshCtx, c.organizationID, c.mcpServerID, c.projectID, c.backend, toolRecordsFromSDK(tools)); err != nil {
			return fmt.Errorf("record upstream tools: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("refresh tool catalog: %w", err)
	}

	catalog, err = c.store.ToolCatalog(ctx, c.mcpServerID, c.projectID)
	if err != nil {
		return "", fmt.Errorf("reread tool catalog: %w", err)
	}
	if disposition, recorded := catalog[name]; recorded {
		return disposition, nil
	}
	if outcome == toolCatalogRefreshFailedRecently {
		return "", errToolCatalogRefreshUnavailable
	}
	if outcome == toolCatalogLookupSkipped {
		c.metrics.RecordToolLookupSkipped(ctx, c.organizationID)
	}
	return "", errToolNotOnUpstream
}

var errTunnelReadOnlyUnverified = &proxy.RejectError{
	Code:    proxy.RejectCodeForbidden,
	Message: "The server no longer confirms this tool is read-only. Review its annotations in Inspect.",
	Data:    nil,
}

type readOnlyTunnelCallKey struct{}

// WithReadOnlyTunnelCall carries the gateway's original requirement through
// dispatch, even if the catalog changes while the caller dials the member.
func WithReadOnlyTunnelCall(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlyTunnelCallKey{}, true)
}

// liveTunnelDisposition uses this caller's credentials. Never write the result
// back: the stored classification can be an intentional operator restriction.
func (c *toolCatalogSync) liveTunnelDisposition(ctx context.Context, call *proxy.ToolsCallRequest) (string, error) {
	if call.UserRequest == nil || call.UserRequest.UserHTTPRequest == nil || c.listSession == nil {
		return "", errToolCatalogRefreshUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, toolCatalogRefreshTimeout)
	defer cancel()
	ctx = proxy.WithSessionTool(ctx, call.Params.Name, call.Params.Meta)
	tools, err := c.listSession(ctx, call.UserRequest.UserHTTPRequest)
	if err != nil {
		return "", fmt.Errorf("verify tunnel tool: %w", err)
	}
	match := proxy.UniqueSessionTool(tools, call.Params.Name)
	if match == nil {
		return "", errToolNotOnUpstream
	}
	a := match.Annotations
	if a == nil {
		return authz.DispositionUnannotated, nil
	}
	disposition, _ := authz.DispositionFromHints(&a.ReadOnlyHint, a.DestructiveHint, &a.IdempotentHint, a.OpenWorldHint)
	return disposition, nil
}

// toolCatalogRefreshKey scopes shared lookups and cooldowns to one caller on one
// server and backend generation, because a lookup runs with that caller's
// outbound credential and a backend switch must not inherit the prior backend's
// cooldown. Assistants, device agents and principal credentials have no user id,
// so the authenticated actor comes first.
func toolCatalogRefreshKey(ctx context.Context, mcpServerID, backendSourceID string) string {
	scope := mcpServerID
	if backendSourceID != "" {
		scope = mcpServerID + "\x00" + backendSourceID
	}
	if actor, ok := contextvalues.AuthenticatedActor(ctx); ok {
		return scope + "\x00" + actor.String()
	}
	if authCtx, ok := contextvalues.GetAuthContext(ctx); ok && authCtx != nil {
		return scope + "\x00" + authCtx.UserID
	}
	return scope
}

// recordListed adds tools from an unfiltered tools/list response that the catalog
// has no entry for, and writes nothing when every tool already has one.
func (c *toolCatalogSync) recordListed(ctx context.Context, list *proxy.ToolsListResponse) error {
	limit := proxy.MaxUpstreamToolListSize
	if c.backend.TunneledMCPServerID != "" {
		limit = proxy.MaxTunnelToolListSize
	}
	if len(list.Result.Tools) > limit {
		return fmt.Errorf("record listed tools: upstream exceeded the %d-tool limit", limit)
	}

	catalog, err := c.store.ToolCatalog(ctx, c.mcpServerID, c.projectID)
	if err != nil {
		return fmt.Errorf("read tool catalog: %w", err)
	}

	allRecorded := true
	for _, tool := range list.Result.Tools {
		if tool == nil {
			return errors.New("record listed tools: upstream listed a null tool")
		}
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			continue
		}
		if _, recorded := catalog[name]; !recorded {
			allRecorded = false
			break
		}
	}
	if allRecorded {
		return nil
	}

	listed, err := toolRecordsFromWire(list)
	if err != nil {
		return err
	}

	missing := make([]tooldisposition.ToolRecord, 0, len(listed))
	for _, tool := range listed {
		if _, recorded := catalog[strings.TrimSpace(tool.ToolName)]; !recorded {
			missing = append(missing, tool)
		}
	}
	if err := c.store.RecordMissingTools(ctx, c.organizationID, c.mcpServerID, c.projectID, c.backend, missing); err != nil {
		return fmt.Errorf("record listed tools: %w", err)
	}
	return nil
}

// toolsListCatalogRecorderInterceptor records missing tools from a gateway's
// upstream tools/list on a public remote or tunneled member without applying
// private per-tool RBAC, so gateway discovery initializes dispositions for
// execute_read_only_tool while direct anonymous public traffic cannot trigger
// catalog writes.
type toolsListCatalogRecorderInterceptor struct {
	logger  *slog.Logger
	catalog *toolCatalogSync
}

var _ proxy.ToolsListResponseInterceptor = (*toolsListCatalogRecorderInterceptor)(nil)

func (i *toolsListCatalogRecorderInterceptor) Name() string {
	return "tools-list-catalog-recorder"
}

func (i *toolsListCatalogRecorderInterceptor) InterceptToolsListResponse(ctx context.Context, list *proxy.ToolsListResponse) error {
	if i.catalog == nil || list == nil || list.Result == nil || len(list.Result.Tools) == 0 {
		return nil
	}
	// Public gateway discovery can list more tools than the automatic catalog
	// accepts. Leave those inventories to the gateway's own consent limit;
	// never record a partial list or relax the private enforcement path.
	if len(list.Result.Tools) > proxy.MaxUpstreamToolListSize {
		return nil
	}
	if err := i.catalog.recordListed(ctx, list); err != nil {
		// Public discovery does not authorize calls. A failed catalog update
		// must not hide a valid listing; read-only execution still fails closed.
		i.logger.WarnContext(ctx, "record public gateway tool metadata", attr.SlogMcpServerID(i.catalog.mcpServerID), attr.SlogError(err))
	}
	return nil
}

// Public gateway members do not run private RBAC, but must still honor the
// gateway's read-only requirement in the exact session used for dispatch.
type publicTunnelReadOnlyInterceptor struct {
	catalog *toolCatalogSync
}

func (*publicTunnelReadOnlyInterceptor) Name() string { return "public-tunnel-read-only" }

func (i *publicTunnelReadOnlyInterceptor) InterceptToolsCallRequest(ctx context.Context, call *proxy.ToolsCallRequest) error {
	if ctx.Value(readOnlyTunnelCallKey{}) != true {
		return nil
	}
	live, err := i.catalog.liveTunnelDisposition(ctx, call)
	if err != nil {
		return err
	}
	if live != authz.DispositionReadOnly {
		return errTunnelReadOnlyUnverified
	}
	return nil
}

// PinCatalogListingTransport snapshots p's current forwarding configuration for
// any attached cold tool-catalog refresh, so per-call outcome hooks attached to
// p afterwards (such as gateway member round-tripper state) are not inherited
// or raced when a detached refresh outlives a canceled call.
func PinCatalogListingTransport(p *proxy.Proxy) {
	if p == nil {
		return
	}
	isolated := p.ForwardingCopy()
	// Only cold discovery can outlive the call. Synchronous verification
	// must keep the execution proxy's retry and rejection hooks so failures
	// carry the member's challenge and the call inherits the verified route.
	for _, interceptor := range p.ToolsCallRequestInterceptors {
		if authzInterceptor, ok := interceptor.(*ToolsCallAuthzInterceptor); ok && authzInterceptor.catalog != nil {
			authzInterceptor.catalog.listUpstream = isolated.ListUpstreamTools
		}
	}
}

// wireToolList decodes the annotations of a tools/list result with every hint as
// a pointer. [mcp.ToolAnnotations] holds readOnlyHint and idempotentHint as plain
// bools, which can't tell an explicit false from unset.
type wireToolList struct {
	Tools []struct {
		Name        string `json:"name"`
		Annotations *struct {
			Title           *string `json:"title"`
			ReadOnlyHint    *bool   `json:"readOnlyHint"`
			DestructiveHint *bool   `json:"destructiveHint"`
			IdempotentHint  *bool   `json:"idempotentHint"`
			OpenWorldHint   *bool   `json:"openWorldHint"`
		} `json:"annotations"`
	} `json:"tools"`
}

func toolRecordsFromWire(list *proxy.ToolsListResponse) ([]tooldisposition.ToolRecord, error) {
	if list.RemoteMessage == nil {
		return nil, errors.New("decode listed tools: response carries no remote message")
	}
	response, ok := list.RemoteMessage.Message.(*jsonrpc.Response)
	if !ok {
		return nil, fmt.Errorf("decode listed tools: message is %T", list.RemoteMessage.Message)
	}

	var decoded wireToolList
	if err := json.Unmarshal(response.Result, &decoded); err != nil {
		return nil, fmt.Errorf("decode listed tools: %w", err)
	}

	records := make([]tooldisposition.ToolRecord, 0, len(decoded.Tools))
	for _, tool := range decoded.Tools {
		if strings.TrimSpace(tool.Name) == "" {
			continue
		}
		record := tooldisposition.ToolRecord{ToolName: tool.Name, Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil}
		if a := tool.Annotations; a != nil {
			record.Title = a.Title
			record.ReadOnlyHint = a.ReadOnlyHint
			record.DestructiveHint = a.DestructiveHint
			record.IdempotentHint = a.IdempotentHint
			record.OpenWorldHint = a.OpenWorldHint
		}
		records = append(records, record)
	}
	return records, nil
}

// toolRecordsFromSDK converts tools listed through the SDK client. An explicit
// false readOnlyHint or idempotentHint is recorded as unset, because the SDK type
// can't represent the difference; neither yields a disposition either way.
func toolRecordsFromSDK(tools []*mcp.Tool) []tooldisposition.ToolRecord {
	records := make([]tooldisposition.ToolRecord, 0, len(tools))
	for _, tool := range tools {
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			continue
		}
		record := tooldisposition.ToolRecord{ToolName: tool.Name, Title: nil, ReadOnlyHint: nil, DestructiveHint: nil, IdempotentHint: nil, OpenWorldHint: nil}
		if a := tool.Annotations; a != nil {
			if a.Title != "" {
				record.Title = new(a.Title)
			}
			if a.ReadOnlyHint {
				record.ReadOnlyHint = new(true)
			}
			record.DestructiveHint = a.DestructiveHint
			if a.IdempotentHint {
				record.IdempotentHint = new(true)
			}
			record.OpenWorldHint = a.OpenWorldHint
		}
		records = append(records, record)
	}
	return records
}

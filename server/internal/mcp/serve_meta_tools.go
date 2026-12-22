// Meta MCP drill-down tools over hosted (toolset-backed) members. Execution
// reuses handleToolsCall, so billing, guardian, RBAC, audit, and telemetry
// apply as on direct calls. Proxied members dispatch through their own
// upstream sessions (serve_meta_proxy.go).

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/hostedmcp"
	"github.com/speakeasy-api/gram/server/internal/hostedmcp/hostingstate"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcprequests"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpjsonrpc"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// metaMemberError surfaces as an isError tool result naming only the
// affected member.
type metaMemberError struct {
	message string
}

func (e *metaMemberError) Error() string { return e.message }

// handleMetaDescribeServerCall: one member's catalog as qualified names and
// descriptions, without schemas (describe_tools' job). A member that cannot be
// described is answered as an isError result and returned as the failure.
func (s *Service) handleMetaDescribeServerCall(
	ctx context.Context,
	logger *slog.Logger,
	gate *metaGateContext,
	members []metaMember,
	req *rawRequest,
	argsRaw json.RawMessage,
) (json.RawMessage, *metaMemberFailure, error) {
	var args struct {
		Server string `json:"server"`
	}
	if len(argsRaw) > 0 {
		if err := json.Unmarshal(argsRaw, &args); err != nil {
			return nil, nil, oops.E(oops.CodeInvalid, err, "invalid describe_server arguments").LogWarn(ctx, logger)
		}
	}
	if args.Server == "" {
		return nil, nil, oops.E(oops.CodeInvalid, nil, "server is required").LogWarn(ctx, logger)
	}

	member, ok := s.findNamedMember(ctx, gate, members, args.Server)
	if !ok {
		return nil, nil, unknownMetaMemberError(ctx, logger, gate, args.Server)
	}
	catalog, err := s.describeMetaMember(ctx, logger, gate, member)
	if err != nil {
		if _, ok := errors.AsType[*metaMemberError](err); ok {
			// describe_server names one member, so its arguments are all this
			// member's.
			failure := newMetaMemberFailure(member, err, s.memberFailureMessage(ctx, logger, gate, member, err), argsRaw)
			body, marshalErr := marshalMetaToolError(ctx, logger, req.ID, failure.message)
			return body, &failure, marshalErr
		}
		return nil, nil, err
	}

	described := make([]metamcp.DescribedTool, 0, len(catalog.entries))
	for _, entry := range catalog.entries {
		described = append(described, metamcp.DescribedTool{
			Name:        metamcp.QualifyName(member.slug, entry.Name),
			Description: entry.Description,
		})
	}

	instructions := catalog.instructions
	if member.backend == metaMemberBackendHosted && member.toolsetID.Valid {
		instructions = hostedServerInstructions(ctx, logger, s.mcpMetadataRepo, member.projectID, member.toolsetID.UUID)
	}
	if strings.TrimSpace(instructions) == "" {
		instructions = ""
	}
	structured, err := json.Marshal(metamcp.DescribeServerResult{
		Server: metamcp.ListedServer{
			Slug:      member.slug,
			Name:      member.name,
			SortOrder: int(member.sortOrder),
			Status:    s.memberStatus(ctx, member),
		},
		Instructions: instructions,
		Tools:        described,
	})
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "serialize describe_server result").LogError(ctx, logger)
	}
	body, err := marshalMetaToolCallResult(ctx, logger, req.ID, structured)
	return body, nil, err
}

// handleMetaDescribeToolsCall: full input schemas for the requested
// qualified names; misses land in not_found rather than being dropped. Members
// that cannot be described land in failed and are returned as failures.
func (s *Service) handleMetaDescribeToolsCall(
	ctx context.Context,
	logger *slog.Logger,
	gate *metaGateContext,
	members []metaMember,
	req *rawRequest,
	argsRaw json.RawMessage,
) (json.RawMessage, []metaMemberFailure, error) {
	var args struct {
		Tools []string `json:"tools"`
	}
	if len(argsRaw) > 0 {
		if err := json.Unmarshal(argsRaw, &args); err != nil {
			return nil, nil, oops.E(oops.CodeInvalid, err, "invalid describe_tools arguments").LogWarn(ctx, logger)
		}
	}
	if len(args.Tools) == 0 {
		return nil, nil, oops.E(oops.CodeInvalid, nil, "tools is required").LogWarn(ctx, logger)
	}

	// Group by member so each toolset is described once.
	type memberRequest struct {
		member    metaMember
		toolNames []string
	}
	if len(args.Tools) > metamcp.MaxDescribeTools {
		return nil, nil, oops.E(oops.CodeInvalid, nil, "tools accepts at most %d names per call", metamcp.MaxDescribeTools).LogWarn(ctx, logger)
	}

	requestsBySlug := map[string]*memberRequest{}
	order := []string{}
	notFound := []string{}
	// A repeated name would otherwise emit one full schema per occurrence,
	// so a single request can amplify far beyond the body cap.
	seen := make(map[string]struct{}, len(args.Tools))
	for _, qualified := range args.Tools {
		if _, dup := seen[qualified]; dup {
			continue
		}
		seen[qualified] = struct{}{}
		serverSlug, toolName, err := metamcp.SplitQualifiedName(qualified)
		if err != nil {
			return nil, nil, oops.E(oops.CodeInvalid, err, "invalid tool name: must be of the form serverslug--toolname").LogWarn(ctx, logger)
		}
		member, ok := s.findNamedMember(ctx, gate, members, serverSlug)
		if !ok {
			notFound = append(notFound, qualified)
			continue
		}
		mr, ok := requestsBySlug[serverSlug]
		if !ok {
			mr = &memberRequest{member: member, toolNames: nil}
			requestsBySlug[serverSlug] = mr
			order = append(order, serverSlug)
		}
		mr.toolNames = append(mr.toolNames, toolName)
	}

	described := []metamcp.SchemaTool{}
	failed := []metamcp.FailedServer{}
	var failures []metaMemberFailure
	for _, slug := range order {
		mr := requestsBySlug[slug]
		catalog, err := s.describeMetaMember(ctx, logger, gate, mr.member)
		if err != nil {
			// A member outage degrades only that member: its names land in
			// failed while every other member is still described.
			if _, ok := errors.AsType[*metaMemberError](err); ok {
				failure := newMetaMemberFailure(mr.member, err, s.memberFailureMessage(ctx, logger, gate, mr.member, err), describeToolsMemberArguments(mr.member.slug, mr.toolNames))
				failures = append(failures, failure)
				failed = append(failed, metamcp.FailedServer{Server: mr.member.slug, Message: failure.message})
				continue
			}
			// Members already found unreachable keep their failed rows.
			return nil, failures, err
		}
		for _, toolName := range mr.toolNames {
			entry, ok := catalog.byName[toolName]
			if !ok {
				notFound = append(notFound, metamcp.QualifyName(mr.member.slug, toolName))
				continue
			}
			described = append(described, metamcp.SchemaTool{
				Title:        entry.Title,
				OutputSchema: entry.OutputSchema,
				Icons:        entry.Icons,
				Execution:    entry.Execution,
				Meta:         entry.Meta,
				Name:         metamcp.QualifyName(mr.member.slug, entry.Name),
				Description:  entry.Description,
				InputSchema:  entry.InputSchema,
				Annotations:  entry.Annotations,
			})
		}
	}

	structured, err := json.Marshal(metamcp.DescribeToolsResult{
		Tools:    described,
		NotFound: notFound,
		Failed:   failed,
	})
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "serialize describe_tools result").LogError(ctx, logger)
	}
	body, err := marshalMetaToolCallResult(ctx, logger, req.ID, structured)
	return body, failures, err
}

// describeToolsMemberArguments is the describe_tools arguments narrowed to the
// names of one member, so a failed row on that member lists only its own
// tools.
func describeToolsMemberArguments(slug string, toolNames []string) []byte {
	qualified := make([]string, 0, len(toolNames))
	for _, toolName := range toolNames {
		qualified = append(qualified, metamcp.QualifyName(slug, toolName))
	}
	arguments, err := json.Marshal(map[string][]string{"tools": qualified})
	if err != nil {
		return nil
	}
	return arguments
}

// memberToolDispositions is which member tools one gateway call may run.
type memberToolDispositions string

const (
	// memberToolAnyDisposition runs any member tool the caller may call.
	memberToolAnyDisposition memberToolDispositions = "any"

	// memberToolReadOnly runs only member tools whose effective annotations
	// classify them read-only, the classification per-tool RBAC uses.
	memberToolReadOnly memberToolDispositions = "read_only"
)

// readOnlyToolRefusal is the isError message for a tool that
// execute_read_only_tool may not run.
func readOnlyToolRefusal(toolName string) string {
	return fmt.Sprintf("tool %q is not annotated read-only, so %s cannot run it; call it with %s instead", toolName, metamcp.ToolExecuteReadOnlyTool, metamcp.ToolExecuteTool)
}

// handleMetaExecuteToolCall routes into the member's hosted dispatch. The
// synthetic tools/call carries the outer request ID, so the dispatch envelope
// answers directly; the result's _meta identity stays the member's. toolName
// is the gateway tool called, execute_tool or execute_read_only_tool.
func (s *Service) handleMetaExecuteToolCall(
	ctx context.Context,
	logger *slog.Logger,
	gate *metaGateContext,
	members []metaMember,
	req *rawRequest,
	toolName string,
	argsRaw json.RawMessage,
	meta *mcprequests.WireMeta,
	dispositions memberToolDispositions,
) (json.RawMessage, error) {
	start := time.Now()
	qualified, arguments, err := processExecuteToolCall(ctx, logger, argsRaw)
	if err != nil {
		s.logMetaToolCallFailure(ctx, gate, toolName, argsRaw, newMetaToolCallAttempt(start), err)
		return nil, err
	}

	return s.executeMetaMemberTool(ctx, logger, gate, members, req, qualified, arguments, meta, dispositions)
}

// executeMetaMemberTool is shared by Direct calls, Progressive execute_tool
// and execute_read_only_tool, and Code Mode. A call that fails before its
// member dispatch writes the member's tool_call row is logged here, so every
// failed call leaves one row stamped with this gateway.
func (s *Service) executeMetaMemberTool(ctx context.Context, logger *slog.Logger, gate *metaGateContext, members []metaMember, req *rawRequest, qualified string, arguments json.RawMessage, meta *mcprequests.WireMeta, dispositions memberToolDispositions) (json.RawMessage, error) {
	attempt := newMetaToolCallAttempt(time.Now())
	attempt.dispositions = dispositions
	// A row from earlier in the request is about something else, not this call.
	callCtx := contextvalues.WithConnectionReferenceSlot(context.WithValue(ctx, metaToolCallAttemptKey{}, attempt))
	body, err := s.dispatchMetaMemberTool(callCtx, logger, gate, members, req, qualified, arguments, meta, attempt)
	noteGatewayMemberCall(ctx, err == nil && attempt.succeeded)
	if err != nil {
		contextvalues.ReplaceConnectionReference(ctx, contextvalues.ConnectionReference(callCtx))
	}
	if attempt.logged || attempt.proxied || (err == nil && attempt.status == 0) {
		return body, err
	}
	s.logMetaToolCallFailure(ctx, gate, qualified, arguments, attempt, err)
	return body, err
}

// dispatchMetaMemberTool routes one member tool call, recording on attempt
// how far it got and why it failed.
func (s *Service) dispatchMetaMemberTool(ctx context.Context, logger *slog.Logger, gate *metaGateContext, members []metaMember, req *rawRequest, qualified string, arguments json.RawMessage, meta *mcprequests.WireMeta, attempt *metaToolCallAttempt) (json.RawMessage, error) {
	serverSlug, toolName, err := metamcp.SplitQualifiedName(qualified)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid tool name: must be of the form serverslug--toolname").LogWarn(ctx, logger)
	}
	// Resolved before the cached-view check so the named server's check is
	// recorded on both paths; an unknown server is still refused after it.
	member, ok := s.findNamedMember(ctx, gate, members, serverSlug)
	namesLocalTool := false
	if ok {
		_, namesLocalTool = localToolNamed(s.memberLocalTools(ctx, logger, gate.organizationID, member), toolName)
	}
	// A local tool's calls are not the member's tool calls, so a failed one
	// is not written to the tool logs either.
	attempt.localTool = namesLocalTool
	// approved is the tool definition a cached catalog approved, if any.
	var approved *toolListEntry
	if gate.catalog != nil && gate.catalogRef.Mode == toolfilter.CatalogModeCached {
		found := false
		for _, tool := range gate.catalog.Tools {
			if tool.Name == qualified {
				found = true
				approved = tool
				break
			}
		}
		// A member's local tools are not part of what was approved at connect
		// time: access to them follows access to the member, not to any one of
		// its tools.
		if !found && namesLocalTool {
			found = true
			// The member must answer it with that local tool or refuse it.
			ctx = withLocalToolsOnly(ctx)
		}
		if !found {
			// Absence from this cached view does not prove consent excluded a real
			// tool: misspelled, removed, or unknown member tools are absent too.
			attempt.fail(http.StatusForbidden, remotemcp.ToolNotApprovedMessage)
			return marshalMetaToolError(ctx, logger, req.ID, remotemcp.ToolNotApprovedMessage)
		}
	}
	if !ok {
		return nil, unknownMetaMemberError(ctx, logger, gate, serverSlug)
	}
	attempt.member = &member
	if err := s.validateCatalogMember(ctx, gate, member, catalogCheckRecorded); err != nil {
		if _, ok := errors.AsType[*metaMemberError](err); ok {
			message := s.callFailureMessage(ctx, logger, gate, member, err)
			attempt.fail(metaMemberErrorStatus(err), memberTelemetryFailureMessage(err, message))
			return marshalMetaMemberFailure(ctx, logger, req.ID, err, message)
		}
		if denied, ok := errors.AsType[*oops.ShareableError](err); ok && (denied.Code == oops.CodeForbidden || denied.Code == oops.CodeNotFound) {
			return nil, err
		}
		return nil, oops.E(oops.CodeUnavailable, err, "could not verify the approved server; retry shortly").LogError(ctx, logger)
	}
	if member.backend == metaMemberBackendPlatform {
		return s.executePlatformMemberTool(ctx, logger, gate, member, req, toolName, arguments, meta, attempt)
	}
	if member.backend != metaMemberBackendHosted {
		// A hosted member's tool is checked once handleToolsCall resolves it.
		if attempt.dispositions == memberToolReadOnly {
			dispositions, err := s.remoteProxyManager.Dispositions(ctx, member.serverID.String(), member.projectID.String())
			if err != nil {
				return nil, oops.E(oops.CodeUnavailable, err, "could not read the tool's annotations; retry shortly").LogError(ctx, logger)
			}
			// A tool the catalog has not recorded has no disposition and is refused.
			readOnly := dispositions[toolName] == authz.DispositionReadOnly
			if member.tunneledServerID.Valid {
				ctx = remotemcp.WithReadOnlyTunnelCall(ctx)
			}
			if !readOnly {
				message := readOnlyToolRefusal(toolName)
				attempt.fail(http.StatusForbidden, message)
				return marshalMetaToolError(ctx, logger, req.ID, message)
			}
		}
		if approved != nil {
			ctx = withApprovedParamHeaders(ctx, logger, approved.InputSchema, arguments)
		}
		return s.executeProxiedMemberTool(ctx, logger, gate, member, req, toolName, arguments, meta)
	}

	toolset, hosting, inputs, err := s.buildMemberDispatch(ctx, logger, gate, member)
	if err != nil {
		if failure, ok := errors.AsType[memberConnectionError](err); ok {
			s.recordMemberFailure(ctx, gate, member, uuid.Nil, failure.code)
		}
		if _, ok := errors.AsType[*metaMemberError](err); ok {
			message := s.memberChoiceFailureMessage(ctx, gate, member, err)
			attempt.fail(metaMemberErrorStatus(err), memberTelemetryFailureMessage(err, message))
			return marshalMetaToolError(ctx, logger, req.ID, message)
		}
		return nil, err
	}
	attempt.toolsetSlug = toolset.Slug

	// Pre-dispatch security check so an unsatisfied member surfaces as a
	// member-scoped result (as in serveToolsetResolved). Members keep their
	// toolset's hosting publicness.
	satisfied, failureCode, err := s.checkToolsetSecurityOutcome(ctx, toolset, hosting.Public, inputs)
	if err != nil || !satisfied {
		s.recordMemberFailure(ctx, gate, member, uuid.Nil, failureCode)
	}
	if err != nil {
		return nil, err
	}
	if !satisfied {
		message := fmt.Sprintf("server %q requires authentication that this meta MCP session does not satisfy", member.slug)
		attempt.fail(http.StatusUnauthorized, message)
		return marshalMetaToolError(ctx, logger, req.ID, message)
	}
	ctx = withMemberProjectAuthContext(ctx, toolset.ProjectID)

	// The outer request's _meta rides along: the member dispatch serves the
	// same client, so its telemetry (client identity, protocol declaration)
	// must see the metadata a direct call would carry.
	params, err := json.Marshal(toolsCallParams{
		Name:      toolName,
		Arguments: arguments,
		Meta:      meta,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "marshal member tool call params").LogError(ctx, logger)
	}
	syntheticReq := &rawRequest{
		JSONRPC: "2.0",
		ID:      req.ID,
		Method:  mcpversions.MethodToolsCall,
		Params:  params,
	}

	// The authoritative route fronts a meta MCP, not the hosted member's
	// mcp_server. Meta resources are outside the mcp_tool_execution contract,
	// so do not report the synthetic member dispatch as hosted coverage.
	body, err := handleToolsCall(ctx, logger, s.metrics, nil, s.authz, s.db, s.env,
		inputs, syntheticReq, s.toolProxy, s.billingTracker, s.billingRepository, &s.toolsetCache,
		s.telemLogger, s.toolCallLogger, s.vectorToolStore, s.mcpMetadataRepo, s.auditLogger,
		// The member's local tools are answered here, after the checks this
		// dispatch makes, exactly where its own tools would be dispatched.
		s.platformExtras, s.sessionClientInfo, s.scanEvaluator, s.hostedLocalTools)
	// A refusal keeps its own code, as on a hosted server; otherwise the provider's rejection is recorded.
	code, refused := toolsCallRefusal(err)
	if !refused {
		code = inputs.upstreamRejection
		// An anonymous caller's rejected bearer says nothing about a person's access.
		if code == mcpconnectionattempts.CodeProviderRejected && gate.resolvedSubject(ctx) == nil {
			code = mcpconnectionattempts.Code{}
		}
	}
	if code != (mcpconnectionattempts.Code{}) {
		s.recordMemberFailure(ctx, gate, member, uuid.Nil, code)
	}
	if err != nil {
		// A member's execution failure must degrade that member, not the
		// call: on a multi-member gateway an aborted JSON-RPC call reads as
		// a gateway fault. Internal faults (unexpected errors and server
		// invariant violations) keep the error envelope.
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok &&
			shareable.Code != oops.CodeUnexpected && shareable.Code != oops.CodeInvariantViolation {
			// An unknown tool or invalid call refused before dispatch is one
			// the program can correct.
			if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok && !invocation.dispatched &&
				(shareable.Code == oops.CodeNotFound || shareable.Code == oops.CodeInvalid) {
				invocation.rejected = true
			}
			message := fmt.Sprintf("server %q failed to execute %q: %s", member.slug, toolName, oops.Innermost(shareable).Error())
			attempt.fail(shareable.HTTPStatus(ctx), message)
			return marshalMetaToolError(ctx, logger, req.ID, message)
		}
		return nil, err
	}
	if inputs.backendAnswered {
		s.recordMemberServed(ctx, gate, member, uuid.Nil)
	}
	if inputs.resultSucceeded {
		attempt.succeeded = true
	}
	return body, nil
}

// memberCatalog is one member's permission-filtered tool inventory.
type memberCatalog struct {
	entries []*toolListEntry
	byName  map[string]*toolListEntry
	// local names the entries that are the member's local tools. Consent
	// and the catalogs it freezes leave them out: access to them follows
	// access to the member, not approval of any one of its tools.
	local      map[string]struct{}
	incomplete bool
	// From a live upstream handshake. Cached catalogs do not probe upstream.
	instructions string
}

// describeMemberToolset loads the member's catalog via the same model view
// its own tools/list uses. Duplicate names are dropped from byName so they
// fail deterministically.
func (s *Service) describeMemberToolset(
	ctx context.Context,
	logger *slog.Logger,
	gate *metaGateContext,
	member metaMember,
) (*memberCatalog, error) {
	toolset, hosting, _, err := s.loadMemberToolset(ctx, logger, gate, member)
	if err != nil {
		return nil, err
	}

	var variationsGroupID *uuid.UUID
	if member.toolVariationsGroupID.Valid {
		id := member.toolVariationsGroupID.UUID
		variationsGroupID = &id
	} else if toolset.ToolVariationsGroupID.Valid {
		id := toolset.ToolVariationsGroupID.UUID
		variationsGroupID = &id
	}

	described, err := mv.DescribeToolset(ctx, logger, s.db, mv.ProjectID(toolset.ProjectID), mv.ToolsetSlug(conv.ToLower(toolset.Slug)), &s.toolsetCache, variationsGroupID, s.platformExtras...)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "describe member toolset").LogError(ctx, logger)
	}

	catalog := &memberCatalog{entries: nil, byName: map[string]*toolListEntry{}, local: nil, incomplete: false, instructions: ""}
	duplicates := map[string]bool{}
	for _, tool := range described.Tools {
		entry := toolToListEntry(tool)
		if entry == nil || entry.Name == "" {
			catalog.incomplete = true
			continue
		}
		if _, exists := catalog.byName[entry.Name]; exists {
			catalog.incomplete = true
			duplicates[entry.Name] = true
			continue
		}
		catalog.byName[entry.Name] = entry
	}
	// Duplicated names are dropped so describe never presents an ambiguous
	// name; handleToolsCall refuses the same names on the execute side.
	for name := range duplicates {
		delete(catalog.byName, name)
	}

	// Parity with the direct surface's tools/list: private authenticated
	// toolsets filter per-tool mcp:connect with tools/call's dimensions, so
	// describe never discloses a tool the member endpoint would hide.
	if gate.authenticated && !hosting.Public {
		allowed, err := filterToolsByMCPConnect(ctx, logger, s.authz, toolset.ID.String(), toolset.ProjectID.String(), slices.Collect(maps.Values(catalog.byName)))
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, memberDiscoveryError{metaMemberError: &metaMemberError{message: fmt.Sprintf("server %q did not answer in time", member.slug)}, status: 0, retryable: false, retryAfter: 0, method: ""}
		}
		if err != nil {
			return nil, err
		}
		catalog.byName = make(map[string]*toolListEntry, len(allowed))
		for _, entry := range allowed {
			catalog.byName[entry.Name] = entry
		}
	}

	for _, tool := range described.Tools {
		entry := toolToListEntry(tool)
		if entry == nil {
			continue
		}
		if kept, ok := catalog.byName[entry.Name]; ok {
			catalog.entries = append(catalog.entries, kept)
		}
	}
	return withLocalToolsInCatalog(catalog, s.memberLocalTools(ctx, logger, gate.organizationID, member)), nil
}

// withMemberProjectAuthContext scopes the caller's auth context to a hosted
// member's project for that member's dispatch. Agent and organization
// gateways carry no project, and a project gateway's project need not be the
// member's, yet project-bound runtimes such as Platform tools run in the
// member's project. Call it only after the member is admitted.
func withMemberProjectAuthContext(ctx context.Context, projectID uuid.UUID) context.Context {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ctx
	}
	if authCtx.ProjectID != nil && *authCtx.ProjectID == projectID {
		return ctx
	}
	// Copy: the caller's auth context is shared across members.
	scoped := *authCtx
	scoped.ProjectID = &projectID
	scoped.ProjectSlug = nil
	return contextvalues.SetAuthContext(ctx, &scoped)
}

// buildMemberDispatch assembles mcpInputs for one member as
// ServeToolsetResolved would, with meta-surface decisions: static mode, no
// header env vars or ?tags=, environment = member environment_id then
// toolset default, tokens from the meta gate.
func (s *Service) buildMemberDispatch(
	ctx context.Context,
	logger *slog.Logger,
	gate *metaGateContext,
	member metaMember,
) (*toolsets_repo.Toolset, hostingstate.Hosting, *mcpInputs, error) {
	toolset, hosting, projectID, err := s.loadMemberToolset(ctx, logger, gate, member)
	if err != nil {
		return nil, hostingstate.NotHosted(), nil, err
	}

	// A hosted member accepts only an unqualified token for its exact
	// registration. In particular, a token resolved for a different member
	// (even at the same provider) must never become a tool input.
	tokens, err := s.resolveMemberTokens(ctx, gate, member)
	var qualified map[uuid.UUID]remotesessions.UpstreamToken
	if err == nil {
		qualified, err = hostedMemberTokens(tokens, member)
	}
	if err != nil {
		switch {
		case errors.Is(err, remotesessions.ErrClientCredentialMisconfigured), errors.Is(err, remotesessions.ErrClientCredentialUnavailable),
			errors.Is(err, remotesessions.ErrStoredSignInUnreadable), errors.Is(err, remotesessions.ErrRemoteSessionUnavailable):
			err = metaMemberClientCredentialError(member, err)
		case errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured), errors.Is(err, remotesessions.ErrChosenClientUnbound):
			err = &metaMemberError{message: fmt.Sprintf("server %q has no usable Authorization Server configuration", member.slug)}
		case errors.Is(err, remotesessions.ErrNoValidToken):
			err = &metaMemberError{message: fmt.Sprintf("server %q needs an Authorization Server connection", member.slug)}
		}
		return nil, hostingstate.NotHosted(), nil, withMemberConnectLink(err, member, gate.memberCallerURL(member))
	}
	tokenInputs, err := appendRemoteSessionTokenInputs(nil, qualified)
	if err != nil {
		return nil, hostingstate.NotHosted(), nil, oops.E(oops.CodeUnexpected, err, "resolve Authorization Server tokens for meta MCP member").LogError(ctx, logger)
	}

	var environment string
	if gate.authenticated {
		environment = conv.PtrValOr(conv.FromPGText[string](toolset.DefaultEnvironmentSlug), "")
		if member.environmentID.Valid {
			row, err := environmentsrepo.New(s.db).GetEnvironmentByID(ctx, environmentsrepo.GetEnvironmentByIDParams{
				ID:        member.environmentID.UUID,
				ProjectID: projectID,
			})
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				// Dangling environment: keep the toolset default.
			case err != nil:
				return nil, hostingstate.NotHosted(), nil, oops.E(oops.CodeUnexpected, err, "load member environment").LogError(ctx, logger)
			default:
				environment = row.Slug
			}
		}
	}

	var variationsGroupID *uuid.UUID
	if member.toolVariationsGroupID.Valid {
		id := member.toolVariationsGroupID.UUID
		variationsGroupID = &id
	} else if toolset.ToolVariationsGroupID.Valid {
		id := toolset.ToolVariationsGroupID.UUID
		variationsGroupID = &id
	}

	serverID := member.serverID
	inputs := &mcpInputs{
		request:               gate.request,
		projectID:             projectID,
		organizationID:        toolset.OrganizationID,
		toolset:               toolset.Slug,
		environment:           environment,
		environmentID:         uuid.Nil,
		mcpEnvVariables:       nil,
		oauthTokenInputs:      tokenInputs,
		authenticated:         gate.authenticated,
		sessionID:             gate.sessionID,
		chatID:                gate.chatID,
		mode:                  ToolModeStatic,
		userID:                gate.userID,
		externalUserID:        gate.externalUserID,
		apiKeyID:              gate.apiKeyID,
		toolVariationsGroupID: variationsGroupID,
		mcpServerID:           &serverID,
		mcpEndpointID:         nil,
		attributionServerID:   nil,
		feedbackToolEnabled:   member.feedbackToolEnabled,
		// Meta members keep their toolset-keyed per-tool checks; the meta
		// surface's RBAC model is outside the wrapper-governance cutover.
		// Publicness is the hosting state the member was admitted under.
		wrapperRBACResourceID:    "",
		wrapperIsPublic:          new(hosting.Public),
		metaMcpServerID:          gate.metaServerID.String(),
		clientInfoScope:          metaClientInfoScope(gate.metaServerID),
		serverIdentity:           hostedIdentity(serverID, member.name, toolset.ID, toolset.Name),
		toolsetID:                uuid.NullUUID{UUID: toolset.ID, Valid: true},
		toolsetIsPublic:          new(hosting.Public),
		tags:                     nil,
		protocolVersion:          gate.protocolVersion,
		identityCoverageRecorded: false,
		toolSelection:            nil,
		skillsOverMCP:            nil,
		upstreamRejection:        mcpconnectionattempts.Code{},
		backendAnswered:          false,
		resultSucceeded:          false,
	}
	return toolset, hosting, inputs, nil
}

// hostedMemberTokens accepts only an unqualified credential for the unique
// registration already admitted on this server. An issuer match is not a
// placement; even a single token must match the actual registration.
func hostedMemberTokens(tokens map[uuid.UUID]remotesessions.UpstreamToken, member metaMember) (map[uuid.UUID]remotesessions.UpstreamToken, error) {
	if len(member.associatedClients) != 1 || len(tokens) == 0 {
		return nil, nil
	}
	var qualified map[uuid.UUID]remotesessions.UpstreamToken
	for issuer, token := range tokens {
		if !member.associatedClients[token.RemoteSessionClientID] || token.Resource != "" {
			continue
		}
		if qualified != nil {
			return nil, fmt.Errorf("hosted member %q resolved multiple credentials for its assigned registration", member.slug)
		}
		qualified = map[uuid.UUID]remotesessions.UpstreamToken{issuer: token}
	}
	for _, token := range qualified {
		if token.ClientCredentialErr != nil {
			return nil, metaMemberClientCredentialError(member, token.ClientCredentialErr)
		}
	}
	return qualified, nil
}

// loadMemberToolset loads the member's toolset row, applying the member
// endpoint's own privacy rule for non-public toolsets.
func (s *Service) loadMemberToolset(
	ctx context.Context,
	logger *slog.Logger,
	gate *metaGateContext,
	member metaMember,
) (*toolsets_repo.Toolset, hostingstate.Hosting, uuid.UUID, error) {
	if !member.toolsetID.Valid {
		return nil, hostingstate.NotHosted(), uuid.Nil, oops.E(oops.CodeUnexpected, nil, "hosted member %q has no toolset", member.slug).LogError(ctx, logger)
	}
	toolset, err := toolsets_repo.New(s.db).GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{
		ID: member.toolsetID.UUID,
		// The member's own project: an agent gateway's members are not all in
		// one, and a mismatch here reads as "not servable" rather than failing
		// loudly, so it would silently hide members.
		ProjectID: member.projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, hostingstate.NotHosted(), uuid.Nil, &metaMemberError{message: fmt.Sprintf("server %q is not currently servable", member.slug)}
	case err != nil:
		return nil, hostingstate.NotHosted(), uuid.Nil, oops.E(oops.CodeUnexpected, err, "load member toolset").LogError(ctx, logger)
	}
	hosting, _, err := hostedmcp.LoadServerState(ctx, s.db, toolset)
	if err != nil {
		return nil, hostingstate.NotHosted(), uuid.Nil, oops.E(oops.CodeUnexpected, err, "load member hosting state").LogError(ctx, logger)
	}
	// Match direct wrapper dispatch: only the canonical wrapper gates on the
	// toolset's hosting state. Independently configured servers use their own
	// visibility, already checked during member admission.
	if member.serverID == toolset.ID && !hosting.Enabled {
		return nil, hostingstate.NotHosted(), uuid.Nil, &metaMemberError{message: fmt.Sprintf("server %q is not currently servable", member.slug)}
	}
	allowed, err := s.memberToolsetConnectAllowed(ctx, s.newMandatoryShadow(ctx, toolset.OrganizationID), mandatorySurfaceGatewayMember, gate.authenticated, &toolset, hosting.Public)
	if err != nil {
		return nil, hostingstate.NotHosted(), uuid.Nil, oops.E(oops.CodeUnexpected, err, "check toolset-level authz").LogError(ctx, logger)
	}
	if !allowed {
		// Unauthorized reads as nonexistent (as in ServeToolsetResolved).
		return nil, hostingstate.NotHosted(), uuid.Nil, oops.E(oops.CodeNotFound, nil, "unknown server %q; call list_servers to see available servers", member.slug).LogWarn(ctx, logger)
	}
	return &toolset, hosting, toolset.ProjectID, nil
}

// memberToolsetConnectAllowed applies a non-public toolset's own mcp:connect
// gate, matching ServeToolsetResolved's connection check. Grants context was
// prepared when the member snapshot was resolved. Whether the check is
// recorded follows ctx: admission and listings pass authz.WithoutChallenges,
// and a call that named a private member already recorded the same check, so
// the request keeps one.
func (s *Service) memberToolsetConnectAllowed(ctx context.Context, shadow *mandatoryShadow, shadowSurface string, authenticated bool, toolset *toolsets_repo.Toolset, public bool) (bool, error) {
	connect := authz.MCPServer(authz.MCPServerIDOf(toolset.ID), authz.ProjectIDOf(toolset.ProjectID)).Connect()
	visibility := mcpservers.VisibilityPrivate
	if public {
		visibility = mcpservers.VisibilityPublic
	}
	if !public && !authenticated {
		shadow.recordServer(ctx, shadowSurface, false, authz.MandatoryServerPrivate, connect)
		return false, nil
	}
	refusal, err := s.memberConnectDecision(ctx, shadow, shadowSurface, visibility, connect)
	if err != nil {
		return false, fmt.Errorf("check toolset-level authz: %w", err)
	}
	return refusal == nil, nil
}

// marshalMetaToolCallResult wraps structuredContent in the meta MCP's
// tools/call envelope with a mirroring text chunk.
func marshalMetaToolCallResult(ctx context.Context, logger *slog.Logger, id mcpjsonrpc.ID, structured []byte) (json.RawMessage, error) {
	chunk, err := json.Marshal(contentChunk[string, json.RawMessage]{
		Type:     "text",
		MimeType: nil,
		Text:     string(structured),
		Data:     nil,
		Meta:     nil,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize tool result content").LogError(ctx, logger)
	}
	bs, err := json.Marshal(&result[toolCallResult]{
		ID: id,
		Result: toolCallResult{
			Content:           []json.RawMessage{chunk},
			StructuredContent: structured,
			IsError:           false,
		},
		serverIdentity: serverInfoMetaServer,
		cacheHints:     nil,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to serialize tools/call response").LogError(ctx, logger)
	}
	return bs, nil
}

// marshalMetaMemberFailure is marshalMetaToolError for a member failure that
// records, for Code Mode, whether connecting the member is its remedy.
func marshalMetaMemberFailure(ctx context.Context, logger *slog.Logger, id mcpjsonrpc.ID, err error, message string) (json.RawMessage, error) {
	if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok {
		_, credential := errors.AsType[memberCredentialError](err)
		_, stale := errors.AsType[memberStaleChoiceError](err)
		invocation.credential = credential && !stale
		invocation.rejected = invocation.rejected || stale
	}
	return marshalMetaToolError(ctx, logger, id, message)
}

// marshalMetaToolError emits a member-scoped failure as an isError tool
// result rather than a protocol error.
func marshalMetaToolError(ctx context.Context, logger *slog.Logger, id mcpjsonrpc.ID, message string) (json.RawMessage, error) {
	message = contextvalues.AppendConnectionReference(ctx, message)
	if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok {
		invocation.message = message
		return nil, invocation.failure()
	}
	return marshalToolErrorResult(ctx, logger, id, message, serverInfoMetaServer)
}

// marshalToolErrorResult serializes a tools/call result with isError set and
// one text block, under the given server identity.
func marshalToolErrorResult(ctx context.Context, logger *slog.Logger, id mcpjsonrpc.ID, message string, identity serverInfo) (json.RawMessage, error) {
	chunk, err := json.Marshal(contentChunk[string, json.RawMessage]{
		Type:     "text",
		MimeType: nil,
		Text:     message,
		Data:     nil,
		Meta:     nil,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize tool error content").LogError(ctx, logger)
	}
	bs, err := json.Marshal(&result[toolCallResult]{
		ID: id,
		Result: toolCallResult{
			Content:           []json.RawMessage{chunk},
			StructuredContent: nil,
			IsError:           true,
		},
		serverIdentity: identity,
		cacheHints:     nil,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to serialize tools/call response").LogError(ctx, logger)
	}
	return bs, nil
}

// unknownMetaMemberError says when the server is one the caller hid, so the
// model can point them at the connect page instead of calling it missing.
func unknownMetaMemberError(ctx context.Context, logger *slog.Logger, gate *metaGateContext, slug string) error {
	if _, hidden := findMetaMember(gate.hiddenMembers, slug); hidden {
		if gate.connectURL != "" {
			return oops.E(oops.CodeNotFound, nil, "server %q is hidden by the user; they can show it again at %s", slug, gate.connectURL).LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeNotFound, nil, "server %q is hidden by the user", slug).LogWarn(ctx, logger)
	}
	return oops.E(oops.CodeNotFound, nil, "unknown server %q; call list_servers to see available servers", slug).LogWarn(ctx, logger)
}

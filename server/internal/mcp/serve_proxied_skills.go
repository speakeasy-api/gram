// Skills over MCP on remote and tunneled servers: the server's own URL serves
// the skills linked to it in front of the upstream, behind the
// skills-over-mcp flag. The upstream's own skills keep passing through.

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

// proxiedSkills serves the skills linked to one remote or tunneled server to
// one caller, in front of the server's upstream. It answers skills/get and
// resources/read for the URIs of skills it serves and forwards every other
// URI, declares the Skills extension on the upstream's initialize result, and
// adds its skills to the upstream's skills/list.
type proxiedSkills struct {
	logger      *slog.Logger
	resolver    *mcpskills.Resolver
	metrics     *mcpmetrics.Metrics
	read        func(ctx context.Context, req *rawRequest, entry *mcpskills.Entry, resource mcpskills.Resource) (json.RawMessage, error)
	scope       mcpskills.Scope
	attribution *mcpInputs
}

var (
	_ proxy.LocalAnswerer  = (*proxiedSkills)(nil)
	_ proxy.ResponseEditor = (*proxiedSkills)(nil)
)

// attachProxiedSkills makes p serve the skills linked to mcpServer to the
// request's caller. It attaches nothing when the flag is off for the
// organization or the caller names no recipient (see skillRecipientUserID):
// such a caller is served no linked skill, and the upstream's own skills
// reach it unchanged, as before.
func (s *Service) attachProxiedSkills(ctx context.Context, logger *slog.Logger, r *http.Request, p *proxy.Proxy, organizationID string, projectID uuid.UUID, mcpServer *mcpserversrepo.McpServer) {
	if !s.skillsOverMCPEnabledForOrganization(ctx, organizationID) {
		return
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	userID := ""
	if ok && authCtx != nil && authCtx.APIKeyID == "" {
		userID = skillRecipientUserID(ctx, authCtx.UserID)
	}
	if userID == "" {
		// Discovery and skill answers still differ by caller once linked
		// skills are served to others, so no shared cache may keep them.
		p.ResponseEditors = append(p.ResponseEditors, privateSkillsResults{request: r})
		return
	}

	serverID := mcpServer.ID
	attribution := &mcpInputs{ //nolint:exhaustruct_v5 // only the attribution fields matter here
		request:         r,
		projectID:       projectID,
		organizationID:  organizationID,
		authenticated:   true,
		sessionID:       r.Header.Get(proxy.McpSessionIDHeader),
		userID:          authCtx.UserID,
		externalUserID:  authCtx.ExternalUserID,
		mcpServerID:     &serverID,
		clientInfoScope: mcpServerClientInfoScope(mcpServer),
	}
	skills := &proxiedSkills{
		logger:   logger,
		resolver: s.skillResolver,
		metrics:  s.metrics,
		scope: mcpskills.Scope{
			OrganizationID:     organizationID,
			Target:             mcpskills.MCPServerTarget(serverID),
			MemberMCPServerIDs: nil,
			UserID:             userID,
			// Linked skills reach signed-in members here; serving every
			// admitted caller of a public tunnel is a separate opt-in.
			AllAdmittedCallers: false,
		},
		attribution: attribution,
		read:        nil,
	}
	skills.read = func(ctx context.Context, req *rawRequest, entry *mcpskills.Entry, resource mcpskills.Resource) (json.RawMessage, error) {
		return answerSkillRead(ctx, logger, s.skillResolver, s.metrics, s.telemLogger, s.sessionClientInfo, attribution, skills.scope, req, entry, resource, time.Now(), mcpmetrics.SurfaceHosting, serverInfoHostedToolset)
	}
	p.LocalAnswerers = append(p.LocalAnswerers, skills)
	p.ResponseEditors = append(p.ResponseEditors, skills)
}

func (*proxiedSkills) Name() string { return "proxied_skills" }

// AnswerLocally answers skills/get and resources/read for a URI this server's
// linked skills serve. A missing supporting file under a linked skill is
// rejected locally so a shadowed or stale skill file URI never falls through
// to the upstream. Any other URI, and every other method, is forwarded: the
// upstream may serve skills of its own.
func (k *proxiedSkills) AnswerLocally(ctx context.Context, rpcReq *jsonrpc.Request) (json.RawMessage, bool, error) {
	switch rpcReq.Method {
	case mcpversions.MethodSkillsGet, mcpversions.MethodResourcesRead:
	default:
		return nil, false, nil
	}
	req, err := toRawRequest(rpcReq)
	if err != nil {
		return nil, false, nil //nolint:nilerr // a request this view can't decode is the upstream's to answer
	}

	if rpcReq.Method == mcpversions.MethodSkillsGet {
		var params skillsGetParams
		if err := json.Unmarshal(req.Params, &params); err != nil || params.URI == "" {
			return nil, false, nil //nolint:nilerr // malformed params are the upstream's to answer
		}
		entry, err := k.resolver.Get(ctx, k.scope, params.URI)
		switch {
		case errors.Is(err, mcpskills.ErrSkillNotFound):
			return nil, false, nil
		case err != nil:
			return nil, false, fmt.Errorf("get linked skill: %w", err)
		}
		bs, err := marshalSkillsGet(ctx, k.logger, req.ID, *entry, serverInfoHostedToolset)
		return bs, err == nil, err
	}

	uri, ok := skillResourceURI(req.Params)
	if !ok {
		return nil, false, nil
	}
	entry, resource, err := k.resolver.Read(ctx, k.scope, uri)
	switch {
	case errors.Is(err, mcpskills.ErrSkillFileNotFound):
		return nil, false, &proxy.RejectError{
			Code:    proxy.RejectCodeInvalidParams,
			Message: fmt.Sprintf("no skill is served at %s", uri),
			Data:    nil,
		}
	case errors.Is(err, mcpskills.ErrSkillNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("read linked skill: %w", err)
	}
	bs, err := k.read(ctx, req, entry, resource)
	return bs, err == nil, err
}

// EditResponse declares the Skills extension on the upstream's initialize
// (or 2026-07-28 server/discover) result, adds the linked skills to the
// upstream's skills/list, and answers method-not-found refusals from
// tools-only upstreams for the extension and resource methods declared here.
func (k *proxiedSkills) EditResponse(ctx context.Context, edit *proxy.ResponseEdit) error {
	req := k.attribution.request
	switch edit.Request.Method {
	case mcpversions.MethodInitialize, mcpversions.MethodServerDiscover:
		result := edit.Result()
		if result == nil {
			return nil
		}
		declared, err := declareSkillsExtension(req, edit.Request.Method, result)
		if err != nil {
			k.logger.WarnContext(ctx, "failed to declare skills extension on upstream server description", attr.SlogError(err))
			return nil
		}
		edit.SetResult(declared)
		return nil
	case mcpversions.MethodSkillsList:
		return k.editSkillsList(ctx, edit)
	case mcpversions.MethodSkillsGet:
		if isUpstreamMethodNotFound(edit) {
			return rejectMethodNotFoundSkillsGet(edit)
		}
		return privatizeEditResult(req, edit)
	case mcpversions.MethodResourcesList:
		return emptyListOnMethodNotFound(edit, "resources")
	case mcpversions.MethodResourcesTemplatesList:
		return emptyListOnMethodNotFound(edit, "resourceTemplates")
	case mcpversions.MethodResourcesRead:
		if isUpstreamMethodNotFound(edit) {
			return rejectMethodNotFoundResourcesRead(edit)
		}
		if isSkillURIRequest(edit.Request.Params) {
			return privatizeEditResult(req, edit)
		}
		return nil
	default:
		return nil
	}
}

func isUpstreamMethodNotFound(edit *proxy.ResponseEdit) bool {
	code, failed := edit.ErrorCode()
	return failed && code == proxy.RejectCodeMethodNotFound &&
		edit.HTTPStatus() != http.StatusUnauthorized &&
		edit.HTTPStatus() != http.StatusForbidden
}

// validateSinglePageListParams checks the params of a listing Speakeasy answers
// in one page when the upstream returned method-not-found: no cursor is ever
// issued on that fallback, so a non-empty cursor or malformed params are
// invalid params (-32602).
func validateSinglePageListParams(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var params skillsListParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return &proxy.RejectError{
			Code:    proxy.RejectCodeInvalidParams,
			Message: "failed to parse list request",
			Data:    nil,
		}
	}
	if params.Cursor != "" {
		return &proxy.RejectError{
			Code:    proxy.RejectCodeInvalidParams,
			Message: "unknown cursor",
			Data:    nil,
		}
	}
	return nil
}

// rejectMethodNotFoundSkillsGet turns a tools-only upstream's method-not-found
// on skills/get into SEP-2640's invalid-params (-32602) error: this surface
// advertised the Skills extension, and AnswerLocally already verified no
// linked skill matches the URI.
func rejectMethodNotFoundSkillsGet(edit *proxy.ResponseEdit) error {
	if len(edit.Request.Params) == 0 || string(edit.Request.Params) == "null" {
		return &proxy.RejectError{Code: proxy.RejectCodeInvalidParams, Message: "skill URI is required", Data: nil}
	}
	var params skillsGetParams
	if err := json.Unmarshal(edit.Request.Params, &params); err != nil {
		return &proxy.RejectError{Code: proxy.RejectCodeInvalidParams, Message: "failed to parse skills/get request", Data: nil}
	}
	if params.URI == "" {
		return &proxy.RejectError{Code: proxy.RejectCodeInvalidParams, Message: "skill URI is required", Data: nil}
	}
	return &proxy.RejectError{
		Code:    proxy.RejectCodeInvalidParams,
		Message: fmt.Sprintf("no skill is served at %s", params.URI),
		Data:    nil,
	}
}

// rejectMethodNotFoundResourcesRead turns a tools-only upstream's
// method-not-found on resources/read into invalid-params (-32602), matching
// readPlatformResource: this surface declared resources so clients load linked
// skills, and AnswerLocally already checked every linked skill URI.
func rejectMethodNotFoundResourcesRead(edit *proxy.ResponseEdit) error {
	if len(edit.Request.Params) == 0 || string(edit.Request.Params) == "null" {
		return &proxy.RejectError{Code: proxy.RejectCodeInvalidParams, Message: "resource URI is required", Data: nil}
	}
	var params resourceReadParams
	if err := json.Unmarshal(edit.Request.Params, &params); err != nil || params.URI == "" {
		return &proxy.RejectError{Code: proxy.RejectCodeInvalidParams, Message: "resource URI is required", Data: nil}
	}
	if mcpskills.IsSkillURI(params.URI) {
		return &proxy.RejectError{
			Code:    proxy.RejectCodeInvalidParams,
			Message: fmt.Sprintf("no skill is served at %s", params.URI),
			Data:    nil,
		}
	}
	return &proxy.RejectError{
		Code:    proxy.RejectCodeInvalidParams,
		Message: fmt.Sprintf("no resource is served at %s", params.URI),
		Data:    nil,
	}
}

// emptyListOnMethodNotFound answers a resources listing an upstream without
// resources refused with method-not-found by an empty one: the server
// declares resources so clients read linked skills, and a client may list
// resources first. Credential refusals are left alone.
func emptyListOnMethodNotFound(edit *proxy.ResponseEdit, member string) error {
	if !isUpstreamMethodNotFound(edit) {
		return nil
	}
	if err := validateSinglePageListParams(edit.Request.Params); err != nil {
		return err
	}
	empty, err := json.Marshal(map[string][]struct{}{member: {}})
	if err != nil {
		return fmt.Errorf("encode empty %s listing: %w", member, err)
	}
	result, err := spliceResultProtocolFields(empty, serverInfoHostedToolset, cacheHintsCallerVarying)
	if err != nil {
		return fmt.Errorf("splice %s listing protocol fields: %w", member, err)
	}
	edit.SetResult(result)
	return nil
}

// editSkillsList adds the linked skills to the upstream's listing. An upstream
// that does not implement the extension answers method-not-found, which is
// replaced by a listing of the linked skills alone, unless the upstream also
// refused the caller's credentials. Linked skills ride the first page only,
// so the upstream's cursors keep working unchanged.
func (k *proxiedSkills) editSkillsList(ctx context.Context, edit *proxy.ResponseEdit) error {
	req := k.attribution.request
	if code, failed := edit.ErrorCode(); failed {
		if code != proxy.RejectCodeMethodNotFound || edit.HTTPStatus() == http.StatusUnauthorized || edit.HTTPStatus() == http.StatusForbidden {
			return nil
		}
		if err := validateSinglePageListParams(edit.Request.Params); err != nil {
			return err
		}
		entries, err := k.resolver.List(ctx, k.scope)
		if err != nil {
			return fmt.Errorf("list linked skills: %w", err)
		}
		result, err := linkedSkillsListResult(entries)
		if err != nil {
			return err
		}
		edit.SetResult(result)
		return nil
	}

	var params skillsListParams
	if len(edit.Request.Params) > 0 && string(edit.Request.Params) != "null" {
		if err := json.Unmarshal(edit.Request.Params, &params); err != nil {
			return privatizeEditResult(req, edit) //nolint:nilerr // the upstream answered a request it accepted; keep its answer private
		}
	}
	entries, err := k.resolver.List(ctx, k.scope)
	if err != nil {
		return fmt.Errorf("list linked skills: %w", err)
	}
	if len(entries) == 0 {
		return privatizeEditResult(req, edit)
	}
	// Linked skills ride the first page; every page drops an upstream entry
	// a linked skill shadows.
	merged, shadowed, err := mergeLinkedSkills(req, edit.Result(), entries, params.Cursor == "")
	if err != nil {
		k.logger.WarnContext(ctx, "failed to add linked skills to upstream skills/list result", attr.SlogError(err))
		return nil
	}
	for _, uri := range shadowed {
		k.logger.InfoContext(ctx, "linked skill shadows an upstream skill at the same URI", attr.SlogResourceURI(uri))
	}
	edit.SetResult(merged)
	return nil
}

// toRawRequest is the dispatch view of a request the proxy decoded.
func toRawRequest(rpcReq *jsonrpc.Request) (*rawRequest, error) {
	encoded, err := jsonrpc.EncodeMessage(rpcReq)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var req rawRequest
	if err := json.Unmarshal(encoded, &req); err != nil {
		return nil, fmt.Errorf("decode request: %w", err)
	}
	return &req, nil
}

// declareSkillsExtension returns an initialize or server/discover result with the Skills
// extension declared under capabilities.extensions, keeping every other
// member, and the upstream's own declaration when it has one.
func declareSkillsExtension(r *http.Request, method string, result json.RawMessage) (json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(result, &members); err != nil || members == nil {
		return nil, fmt.Errorf("decode initialize result: %w", errors.Join(err, errNotObject(members == nil)))
	}
	var capabilities map[string]json.RawMessage
	if raw, ok := members["capabilities"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &capabilities); err != nil {
			return nil, fmt.Errorf("decode capabilities: %w", err)
		}
	}
	if capabilities == nil {
		capabilities = map[string]json.RawMessage{}
	}
	var extensions map[string]json.RawMessage
	if raw, ok := capabilities["extensions"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &extensions); err != nil {
			return nil, fmt.Errorf("decode extensions: %w", err)
		}
	}
	if extensions == nil {
		extensions = map[string]json.RawMessage{}
	}
	if _, ok := extensions[mcpversions.ExtensionSkills]; !ok {
		extensions[mcpversions.ExtensionSkills] = json.RawMessage(`{}`)
	}

	// Loading a skill is a resources/read, which a client only sends to a
	// server that declares resources.
	if raw, ok := capabilities["resources"]; !ok || string(raw) == "null" {
		capabilities["resources"] = json.RawMessage(`{}`)
	}
	labelSkillsResultPrivate(r, method, members)

	var err error
	if capabilities["extensions"], err = json.Marshal(extensions); err != nil {
		return nil, fmt.Errorf("encode extensions: %w", err)
	}
	if members["capabilities"], err = json.Marshal(capabilities); err != nil {
		return nil, fmt.Errorf("encode capabilities: %w", err)
	}
	out, err := json.Marshal(members)
	if err != nil {
		return nil, fmt.Errorf("encode initialize result: %w", err)
	}
	return out, nil
}

func errNotObject(isNull bool) error {
	if isNull {
		return errors.New("result is not an object")
	}
	return nil
}

// linkedSkillsListResult is a one-page skills/list result holding the linked
// skills alone, private to the caller.
func linkedSkillsListResult(entries []mcpskills.Entry) (json.RawMessage, error) {
	skills := make([]mcpskills.Skill, 0, len(entries))
	for _, entry := range entries {
		skills = append(skills, entry.Wire())
	}
	bs, err := json.Marshal(skillsListResult{Skills: skills, NextCursor: nil})
	if err != nil {
		return nil, fmt.Errorf("encode skills/list result: %w", err)
	}
	result, err := spliceResultProtocolFields(bs, serverInfoHostedToolset, cacheHintsCallerVarying)
	if err != nil {
		return nil, fmt.Errorf("splice skills/list protocol fields: %w", err)
	}
	return result, nil
}

// mergeLinkedSkills appends the linked skills to an upstream skills/list
// result. A linked skill replaces an upstream entry at the same URI, whose
// URI is returned in shadowed. The merged listing depends on the caller, so
// its cache hints are made private with zero ttl.
func mergeLinkedSkills(r *http.Request, result json.RawMessage, entries []mcpskills.Entry, appendLinked bool) (merged json.RawMessage, shadowed []string, err error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(result, &members); err != nil || members == nil {
		return nil, nil, fmt.Errorf("decode skills/list result: %w", errors.Join(err, errNotObject(members == nil)))
	}
	var upstream []json.RawMessage
	if raw, ok := members["skills"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &upstream); err != nil {
			return nil, nil, fmt.Errorf("decode upstream skills: %w", err)
		}
	}

	linked := make(map[string]bool, len(entries))
	for _, entry := range entries {
		linked[entry.URI()] = true
	}
	skills := make([]json.RawMessage, 0, len(upstream)+len(entries))
	for _, raw := range upstream {
		var skill struct {
			URI string `json:"uri"`
		}
		if json.Unmarshal(raw, &skill) == nil && linked[skill.URI] {
			shadowed = append(shadowed, skill.URI)
			continue
		}
		skills = append(skills, raw)
	}
	for _, entry := range entries {
		if !appendLinked {
			break
		}
		bs, err := json.Marshal(entry.Wire())
		if err != nil {
			return nil, nil, fmt.Errorf("encode linked skill: %w", err)
		}
		skills = append(skills, bs)
	}

	if members["skills"], err = json.Marshal(skills); err != nil {
		return nil, nil, fmt.Errorf("encode skills: %w", err)
	}
	labelSkillsResultPrivate(r, mcpversions.MethodSkillsList, members)
	if merged, err = json.Marshal(members); err != nil {
		return nil, nil, fmt.Errorf("encode skills/list result: %w", err)
	}
	return merged, shadowed, nil
}

func predatesMCPCacheHints(r *http.Request) bool {
	if r == nil {
		return false
	}
	revision := mcpversions.Sanitize(r.Header.Get(mcpversions.HTTPHeader))
	return mcpversions.Known(revision) && !mcpversions.AtLeast(revision, mcpversions.Version20260728)
}

// labelSkillsResultPrivate marks an upstream result private with zero ttl so
// no shared cache serves a caller-varying answer across callers. MCP
// 2026-07-28 reads an absent cacheScope as public, so both members are written
// explicitly unless the request uses initialize or a recognized pre-2026-07-28
// revision, where hints are overwritten only when the upstream already sent one.
func labelSkillsResultPrivate(r *http.Request, method string, members map[string]json.RawMessage) bool {
	if method == mcpversions.MethodInitialize || predatesMCPCacheHints(r) {
		_, scoped := members["cacheScope"]
		_, timed := members["ttlMs"]
		if !scoped && !timed {
			return false
		}
	}
	members["cacheScope"] = json.RawMessage(`"private"`)
	members["ttlMs"] = json.RawMessage(`0`)
	return true
}

func isSkillURIRequest(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var params resourceReadParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return false
	}
	return mcpskills.IsSkillURI(params.URI)
}

func privatizeEditResult(r *http.Request, edit *proxy.ResponseEdit) error {
	result := edit.Result()
	if result == nil {
		return nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(result, &members); err != nil || members == nil {
		return nil //nolint:nilerr // an undecodable result is relayed as the upstream sent it
	}
	if !labelSkillsResultPrivate(r, edit.Request.Method, members) {
		return nil
	}
	out, err := json.Marshal(members)
	if err != nil {
		return fmt.Errorf("encode private skills result: %w", err)
	}
	edit.SetResult(out)
	return nil
}

// privateSkillsResults keeps upstream discovery and skill answers out of
// shared caches for a caller who is served no linked skill, on a server that
// serves linked skills to eligible callers.
type privateSkillsResults struct {
	request *http.Request
}

var _ proxy.ResponseEditor = privateSkillsResults{request: nil}

func (privateSkillsResults) Name() string { return "proxied_skills_private_results" }

func (p privateSkillsResults) EditResponse(_ context.Context, edit *proxy.ResponseEdit) error {
	switch edit.Request.Method {
	case mcpversions.MethodInitialize,
		mcpversions.MethodServerDiscover,
		mcpversions.MethodSkillsList,
		mcpversions.MethodSkillsGet:
		return privatizeEditResult(p.request, edit)
	case mcpversions.MethodResourcesRead:
		if isSkillURIRequest(edit.Request.Params) {
			return privatizeEditResult(p.request, edit)
		}
		return nil
	default:
		return nil
	}
}

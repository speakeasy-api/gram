package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/oops"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// handleSkillResourceRead answers resources/read for a file of a served
// skill, its SKILL.md or a supporting file, with the stored content: exactly
// the bytes the file's digest covers. The read is answered from the skill
// distribution rather than a toolset resource: it invokes nothing, so it is
// neither metered nor billed. A successful SKILL.md read is recorded as an
// activation of the served version, best effort, counted on the skill read
// metric, and written to the tool-usage logs as a load of the named skill; a
// URI the caller is not served is the extension's invalid-params error. uri
// is the skill URI the
// request named, already known to have the shape of a served skill; now is
// when the read is recorded as seen.
func handleSkillResourceRead(
	ctx context.Context,
	logger *slog.Logger,
	db *pgxpool.Pool,
	resolver *mcpskills.Resolver,
	metrics *mcpmetrics.Metrics,
	telemLogger *tm.Logger,
	clientInfoStore sessionClientInfoStore,
	payload *mcpInputs,
	req *rawRequest,
	uri string,
	now time.Time,
) (json.RawMessage, error) {
	scope, ok := hostedSkillScope(ctx, logger, db, payload)
	return readServedSkill(ctx, logger, resolver, metrics, telemLogger, clientInfoStore, payload, scope, ok, req, uri, now, mcpmetrics.SurfaceHosting, serverInfoHostedToolset)
}

// readServedSkill answers resources/read for uri from the skills the scope
// serves, recording and logging the read as handleSkillResourceRead
// describes. payload carries the request's attribution for the logs; surface
// and identity name the surface that answered. A surface with no scope (ok
// false) serves no skill at any URI.
func readServedSkill(
	ctx context.Context,
	logger *slog.Logger,
	resolver *mcpskills.Resolver,
	metrics *mcpmetrics.Metrics,
	telemLogger *tm.Logger,
	clientInfoStore sessionClientInfoStore,
	payload *mcpInputs,
	scope mcpskills.Scope,
	ok bool,
	req *rawRequest,
	uri string,
	now time.Time,
	surface mcpmetrics.Surface,
	identity serverInfo,
) (json.RawMessage, error) {
	if !ok {
		return nil, skillNotFound(ctx, logger, mcpskills.ErrSkillNotFound, uri)
	}
	entry, resource, err := resolver.Read(ctx, scope, uri)
	if errors.Is(err, mcpskills.ErrSkillNotFound) {
		return nil, skillNotFound(ctx, logger, err, uri)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read skill").LogError(ctx, logger)
	}
	return answerSkillRead(ctx, logger, resolver, metrics, telemLogger, clientInfoStore, payload, scope, req, entry, resource, now, surface, identity)
}

// answerSkillRead renders an already resolved read of a served skill's file
// and records it, as readServedSkill describes.
func answerSkillRead(
	ctx context.Context,
	logger *slog.Logger,
	resolver *mcpskills.Resolver,
	metrics *mcpmetrics.Metrics,
	telemLogger *tm.Logger,
	clientInfoStore sessionClientInfoStore,
	payload *mcpInputs,
	scope mcpskills.Scope,
	req *rawRequest,
	entry *mcpskills.Entry,
	resource mcpskills.Resource,
	now time.Time,
	surface mcpmetrics.Surface,
	identity serverInfo,
) (json.RawMessage, error) {
	// Whether the URI resolves at all depends on the caller's organization
	// membership, so the content is private to the caller.
	bs, err := marshalSkillRead(ctx, logger, req.ID, resource, identity)
	if err != nil {
		return nil, err
	}

	// Loading a skill is reading its SKILL.md. A supporting file is read
	// after the skill was loaded, so it is counted on the read metric under
	// its own label but not recorded or logged as another activation.
	if !resource.IsManifest() {
		metrics.RecordSkillRead(ctx, surface, mcpmetrics.SkillOriginDistribution, mcpmetrics.SkillResourceSupportingFile)
		return bs, nil
	}

	// The activation is bookkeeping about the read, not part of it: a
	// failure to record it is logged and the content is still served.
	if _, err := resolver.RecordRead(ctx, mcpskills.Read{
		Entry:     *entry,
		UserID:    scope.UserID,
		SessionID: payload.sessionID,
		SeenAt:    now,
	}); err != nil {
		logger.WarnContext(ctx, "failed to record skill read",
			attr.SlogError(err),
			attr.SlogProjectID(entry.ProjectID.String()),
			attr.SlogResourceURI(entry.URI()),
		)
	}
	metrics.RecordSkillRead(ctx, surface, mcpmetrics.SkillOriginDistribution, mcpmetrics.SkillResourceManifest)
	logSkillRead(ctx, logger, telemLogger, clientInfoStore, payload, *entry, len(bs), now)
	return bs, nil
}

// skillToolName is the tool name a skill activation is logged under. The
// telemetry_logs skill_name column materializes from the "skill" argument of
// rows carrying this name, which is how hook-reported Skill tool calls are
// already recognized as skill usage; a load over MCP joins them under the
// same column.
const skillToolName = "Skill"

// logSkillRead writes a served skill read to the tool-usage logs, so it shows
// next to hook-reported skill activations on the Logs and MCP & Tools pages.
// The row is a resource_read, which keeps it apart from a hook call, and it
// carries the server it was served through and the version served.
func logSkillRead(
	ctx context.Context,
	logger *slog.Logger,
	telemLogger *tm.Logger,
	clientInfoStore sessionClientInfoStore,
	payload *mcpInputs,
	entry mcpskills.Entry,
	responseBytes int,
	now time.Time,
) {

	// Only the name is recorded as the argument: the content is not tool IO
	// the caller sent, and the scrub keeps exactly this shape for Skill rows.
	// The scrub reads the tool name from the row's own attributes, before the
	// tool info is merged in, so the name is stamped here too.
	arguments, err := json.Marshal(map[string]string{"skill": entry.Name})
	if err != nil {
		logger.WarnContext(ctx, "failed to encode skill read log arguments", attr.SlogError(err))
		return
	}

	logAttrs := tm.HTTPLogAttributes{}
	logAttrs[attr.EventSourceKey] = string(tm.EventSourceResourceRead)
	logAttrs[attr.ToolNameKey] = skillToolName
	logAttrs[attr.GenAIToolCallArgumentsKey] = string(arguments)
	logAttrs[attr.ResourceURIKey] = entry.URI()
	logAttrs[attr.McpSkillIDKey] = entry.SkillID.String()
	logAttrs[attr.McpSkillVersionIDKey] = entry.VersionID.String()
	logAttrs[attr.McpSkillDigestKey] = entry.Digest()
	logAttrs.RecordStatusCode(http.StatusOK)
	logAttrs.RecordResponseBody(int64(responseBytes))
	logAttrs.RecordTraceContext(ctx)
	logAttrs.RecordAuthenticatedActor(ctx)
	if payload.chatID != "" {
		logAttrs[attr.GenAIConversationIDKey] = payload.chatID
	}
	if payload.externalUserID != "" {
		logAttrs[attr.ExternalUserIDKey] = payload.externalUserID
	}
	if payload.apiKeyID != "" {
		logAttrs[attr.APIKeyIDKey] = payload.apiKeyID
	}
	logAttrs.RecordToolsetSlug(payload.toolset)
	recordServingLogAttrs(logAttrs, payload.servingServerID(), payload.mcpEndpointID)
	if payload.metaMcpServerID != "" {
		logAttrs[attr.MetaMcpServerIDKey] = payload.metaMcpServerID
	}
	if requestContext, _ := contextvalues.GetRequestContext(ctx); requestContext != nil {
		logAttrs.RecordMCPURL(requestContext.Host + requestContext.ReqURL)
	}
	clientIdentity, _ := resolveClientIdentity(ctx, logger, clientInfoStore, payload, nil)
	logAttrs.RecordMCPClient(clientIdentity.Name, clientIdentity.Version)

	telemLogger.Log(ctx, tm.LogParams{
		Timestamp: now,
		ToolInfo: tm.ToolInfo{
			ID:   entry.SkillID.String(),
			URN:  urn.NewSkill(entry.SkillID).String(),
			Name: skillToolName,
			// The skill's own project, which a gateway read can differ from
			// the serving toolset's: skill usage is reported per project.
			ProjectID:      entry.ProjectID.String(),
			DeploymentID:   "",
			OrganizationID: payload.organizationID,
			FunctionID:     nil,
		},
		UserInfo:   tm.UserInfoByID(payload.userID),
		Attributes: logAttrs,
	})
}

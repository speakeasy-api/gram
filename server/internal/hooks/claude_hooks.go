package hooks

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/deviceagenttoken"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// decodeBodySampleLimit caps how many bytes of a failing request body get
// logged, so we don't dump megabytes of OTLP into the logs on every bad
// payload.
const decodeBodySampleLimit = 1024

// maxHooksRequestBodyBytes bounds both the wire and the decompressed size of
// every hooks request body. Hooks are reachable before authentication, so a
// small gzip body must not be able to expand without limit in memory. It
// matches the OTLP export limit of the otel ingest service, since the hooks
// logs and metrics routes carry the same payloads. On the wire the listener's
// constants.MaxRequestBodyBytes is the lower ceiling; this value is what a
// gzip body may expand to.
const maxHooksRequestBodyBytes = 20 * constants.MiB

var errHooksRequestBodyTooLarge = errors.New("hooks request body too large")

// readAtMost reads r fully but never buffers more than limit+1 bytes,
// returning errHooksRequestBodyTooLarge when r holds more than limit bytes.
func readAtMost(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if int64(len(b)) > limit {
		return nil, errHooksRequestBodyTooLarge
	}
	return b, nil
}

// hooksErrorFormatter keeps Goa's default error body but answers
// request_too_large with 413. The hooks design does not declare that error,
// so Goa would otherwise encode it as 400.
func hooksErrorFormatter(ctx context.Context, err error) goahttp.Statuser {
	resp := goahttp.NewErrorResponse(ctx, err)
	if se, ok := errors.AsType[*goa.ServiceError](err); ok && se.Name == string(oops.CodeRequestTooLarge) {
		if er, ok := resp.(*goahttp.ErrorResponse); ok {
			return &requestTooLargeResponse{ErrorResponse: er}
		}
	}
	return resp
}

type requestTooLargeResponse struct {
	*goahttp.ErrorResponse
}

func (*requestTooLargeResponse) StatusCode() int { return http.StatusRequestEntityTooLarge }

// decoderFunc adapts a plain function to the goahttp.Decoder interface so we
// can capture per-request context (logger, raw body, headers) in a closure
// instead of via struct fields. This keeps containedctx happy and keeps the
// decoder factory readable.
type decoderFunc func(v any) error

func (f decoderFunc) Decode(v any) error { return f(v) }

// newHooksRequestDecoder returns a Goa request decoder factory that:
//   - rejects bodies over the route's byte limit, on the wire and after
//     decompression, without buffering more than the limit,
//   - transparently decompresses gzip-encoded request bodies (the OTel
//     Collector otlphttp exporter defaults to compression: gzip),
//   - dispatches to formDecoder for x-www-form-urlencoded bodies,
//   - falls through to the stock JSON decoder otherwise, and
//   - on decode failure, logs the content headers and a body sample so the
//     next opaque 400 is actually diagnosable.
func newHooksRequestDecoder(logger *slog.Logger) func(r *http.Request) goahttp.Decoder {
	return func(r *http.Request) goahttp.Decoder {
		ctx := r.Context()
		contentType := r.Header.Get("Content-Type")
		contentEncodings := r.Header.Values("Content-Encoding")
		contentEncoding := r.Header.Get("Content-Encoding")
		skillUpload := r.URL.Path == "/rpc/hooks.uploadSkillContent"
		limit := int64(maxHooksRequestBodyBytes)
		if skillUpload {
			limit = maxSkillUploadRequestBodyBytes
		}
		logBody := func(body []byte) []byte {
			if skillUpload {
				return nil
			}
			return body
		}
		tooLarge := func(what string) goahttp.Decoder {
			err := oops.E(oops.CodeRequestTooLarge, errHooksRequestBodyTooLarge, "hooks request %s exceeds %d bytes", what, limit).AsGoa(ctx)
			return decoderFunc(func(_ any) error {
				logDecodeFailure(ctx, logger, err, nil, contentType, contentEncoding)
				return err //nolint:wrapcheck // Goa keeps the 413 status only for an unwrapped service error.
			})
		}

		if len(contentEncodings) > 1 {
			_ = r.Body.Close()
			err := oops.E(oops.CodeBadRequest, nil, "Content-Encoding must not be repeated").AsGoa(ctx)
			return decoderFunc(func(_ any) error {
				logDecodeFailure(ctx, logger, err, nil, contentType, contentEncoding)
				return err //nolint:wrapcheck // Goa keeps the 400 status only for an unwrapped service error.
			})
		}

		normalizedEncoding := strings.ToLower(strings.TrimSpace(contentEncoding))
		switch normalizedEncoding {
		case "", "identity", "gzip":
		default:
			_ = r.Body.Close()
			err := oops.E(oops.CodeUnsupportedMedia, nil, "unsupported hooks content encoding %q", normalizedEncoding).AsGoa(ctx)
			return decoderFunc(func(_ any) error {
				logDecodeFailure(ctx, logger, err, nil, contentType, contentEncoding)
				return err //nolint:wrapcheck // Goa keeps the 415 status only for an unwrapped service error.
			})
		}

		if r.ContentLength > limit {
			_ = r.Body.Close()
			return tooLarge("body")
		}
		raw, err := readAtMost(r.Body, limit)
		_ = r.Body.Close()
		if errors.Is(err, errHooksRequestBodyTooLarge) {
			return tooLarge("body")
		}
		if err != nil {
			wrapped := fmt.Errorf("read hooks request body: %w", err)
			return decoderFunc(func(_ any) error {
				logDecodeFailure(ctx, logger, wrapped, nil, contentType, contentEncoding)
				return wrapped
			})
		}

		body := raw
		if normalizedEncoding == "gzip" {
			gz, gerr := gzip.NewReader(bytes.NewReader(raw))
			if gerr != nil {
				wrapped := fmt.Errorf("open gzip reader for hooks request: %w", gerr)
				return decoderFunc(func(_ any) error {
					logDecodeFailure(ctx, logger, wrapped, logBody(raw), contentType, contentEncoding)
					return wrapped
				})
			}
			decompressed, gerr := readAtMost(gz, limit)
			_ = gz.Close()
			if errors.Is(gerr, errHooksRequestBodyTooLarge) {
				return tooLarge("decompressed body")
			}
			if gerr != nil {
				wrapped := fmt.Errorf("decompress gzip hooks request body: %w", gerr)
				return decoderFunc(func(_ any) error {
					logDecodeFailure(ctx, logger, wrapped, logBody(raw), contentType, contentEncoding)
					return wrapped
				})
			}
			body = decompressed
		}

		// Hand the buffered body off to the inner decoder via a fresh reader.
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Content-Encoding")

		var inner goahttp.Decoder
		if strings.Contains(contentType, "application/x-www-form-urlencoded") {
			inner = &formDecoder{r: r}
		} else {
			inner = goahttp.RequestDecoder(r)
		}

		return decoderFunc(func(v any) error {
			if derr := inner.Decode(v); derr != nil {
				logDecodeFailure(ctx, logger, derr, logBody(body), contentType, contentEncoding)
				return fmt.Errorf("decode hooks request body: %w", derr)
			}
			return nil
		})
	}
}

func logDecodeFailure(ctx context.Context, logger *slog.Logger, err error, body []byte, contentType, contentEncoding string) {
	if logger == nil {
		return
	}
	sample := body
	if len(sample) > decodeBodySampleLimit {
		sample = sample[:decodeBodySampleLimit]
	}
	logger.WarnContext(ctx, "hooks request decode failed",
		attr.SlogError(err),
		attr.SlogValueAny(map[string]any{
			"content_type":     contentType,
			"content_encoding": contentEncoding,
			"body_len":         len(body),
			"body_sample":      string(sample),
		}),
	)
}

// formDecoder implements goahttp.Decoder for form-urlencoded data
type formDecoder struct {
	r *http.Request
}

func (d *formDecoder) Decode(v any) error {
	body, err := io.ReadAll(d.r.Body)
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}

	values, err := url.ParseQuery(string(body))
	if err != nil {
		return fmt.Errorf("parse query: %w", err)
	}

	// Convert form values to JSON string and then unmarshal
	// This works because the form keys match the JSON field names
	jsonData := make(map[string]any)
	for key, vals := range values {
		if len(vals) > 0 {
			// Try to unmarshal as JSON if the value looks like JSON
			var parsed any
			if err := json.Unmarshal([]byte(vals[0]), &parsed); err == nil {
				jsonData[key] = parsed
			} else {
				jsonData[key] = vals[0]
			}
		}
	}

	// Marshal back to JSON and unmarshal into the target struct
	jsonBytes, err := json.Marshal(jsonData)
	if err != nil {
		return fmt.Errorf("marshal json: %w", err)
	}

	if err := json.Unmarshal(jsonBytes, v); err != nil {
		return fmt.Errorf("unmarshal json: %w", err)
	}
	return nil
}

// Claude satisfies the generated service interface. The endpoint is
// retired: Attach mounts claudeDeprecatedHandler in its place, so this method
// is never reached over HTTP.
func (s *Service) Claude(context.Context, *gen.ClaudePayload) (*gen.ClaudeHookResult, error) {
	return &gen.ClaudeHookResult{
		Continue:           nil,
		StopReason:         nil,
		SuppressOutput:     nil,
		SystemMessage:      nil,
		HookSpecificOutput: nil,
		Decision:           nil,
		Reason:             nil,
	}, nil
}

// claudeDeprecatedHandler answers every /rpc/hooks.claude request with 200
// and an empty result, without reading the body or checking credentials.
// The endpoint is retired and will be removed; an empty result tells
// Claude Code to carry on as if no hook ran.
func claudeDeprecatedHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("{}"))
}

// refreshMCPListTTL extends the MCP list cache TTL for the session in
// projectID if the key exists. Called on every hook event so the snapshot
// survives as long as the session is active.
func (s *Service) refreshMCPListTTL(ctx context.Context, projectID, sessionID string) {
	if projectID == "" || sessionID == "" {
		return
	}
	if err := s.cache.Expire(ctx, sessionMCPListCacheKey(projectID, sessionID), sessionMCPListTTL); err != nil {
		s.logger.WarnContext(ctx, "failed to refresh MCP list TTL",
			attr.SlogEvent("claude_hook_mcp_list_ttl_refresh_failed"),
			attr.SlogError(err),
		)
	}
	if err := s.cache.Expire(ctx, mcpListOwnerCacheKey(projectID, sessionID), sessionMCPListTTL); err != nil {
		s.logger.DebugContext(ctx, "failed to refresh MCP list owner TTL", attr.SlogError(err))
	}
	if err := s.cache.Expire(ctx, sessionAgentVariantCacheKey(projectID, sessionID), sessionMCPListTTL); err != nil {
		s.logger.WarnContext(ctx, "failed to refresh session agent variant TTL",
			attr.SlogEvent("claude_hook_agent_variant_ttl_refresh_failed"),
			attr.SlogError(err),
		)
	}
}

// authorizePluginRequest checks the Gram-Key and Gram-Project that the claude and ingest
// handlers authenticate themselves; an agent refusal wraps errAgentHooksDenied.
func (s *Service) authorizePluginRequest(ctx context.Context, key, projectSlug string) (context.Context, error) {
	keyScheme := &security.APIKeyScheme{
		Name:           constants.KeySecurityScheme,
		Scopes:         []string{"consumer", "producer", "chat", "hooks"},
		RequiredScopes: []string{"hooks"},
	}
	ctx, err := s.auth.Authorize(ctx, key, keyScheme)
	if err != nil {
		// Admission failures still carry the agent actor: reject, don't downgrade.
		if isAgentActor(ctx) {
			return ctx, fmt.Errorf("%w: %w", errAgentHooksDenied, err)
		}
		return ctx, fmt.Errorf("authorize hook api key: %w", err)
	}
	projectScheme := &security.APIKeyScheme{
		Name:           constants.ProjectSlugSecuritySchema,
		Scopes:         []string{},
		RequiredScopes: []string{"hooks"},
	}
	ctx, err = s.authorizeHooksProject(ctx, projectSlug, projectScheme)
	if err != nil {
		if isAgentActor(ctx) {
			return ctx, fmt.Errorf("%w: %w", errAgentHooksDenied, err)
		}
		return ctx, fmt.Errorf("authorize hook project slug: %w", err)
	}
	return ctx, nil
}

// pluginDeviceAgentToken returns the device-agent token a plugin-driven request
// presented as `Authorization: Bearer`, or "" when it presented none.
func pluginDeviceAgentToken(authorization *string) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(conv.PtrValOr(authorization, "")), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || !deviceagenttoken.IsToken(token) {
		return ""
	}
	return token
}

// authorizeWorkloadPluginRequest admits a device-agent token on the claude and
// ingest endpoints and binds the request's Gram-Project, like the other hooks
// methods. Admission refusals are CodeUnauthorized, grant refusals CodeForbidden.
func (s *Service) authorizeWorkloadPluginRequest(ctx context.Context, token, projectSlug string) (context.Context, error) {
	if s.deviceAgentTokens == nil {
		return ctx, oops.E(oops.CodeUnauthorized, nil, "this deployment does not accept device-agent tokens")
	}
	admitted, _, err := s.deviceAgentTokens.Admit(ctx, token, s.authz)
	if err != nil {
		return ctx, fmt.Errorf("admit device-agent token: %w", err)
	}
	projectScheme := &security.APIKeyScheme{
		Name:           constants.ProjectSlugSecuritySchema,
		Scopes:         []string{},
		RequiredScopes: []string{"hooks"},
	}
	authorized, err := s.authorizeWorkloadProject(admitted, projectSlug, projectScheme)
	if err != nil {
		return ctx, err
	}
	return authorized, nil
}

// workloadHookAuthError keeps a workload refusal's own code (401 to exchange
// again, 403 for a grant the device lacks), and treats anything else as 401.
func workloadHookAuthError(err error) error {
	if shareable, ok := errors.AsType[*oops.ShareableError](err); ok {
		return oops.E(shareable.Code, err, "device-agent token refused")
	}
	return oops.E(oops.CodeUnauthorized, err, "device-agent token refused")
}

func (s *Service) persistHook(ctx context.Context, payload *gen.ClaudePayload, metadata *SessionMetadata) {
	metadata.UserEmail = strings.TrimSpace(metadata.UserEmail)
	if metadata.UserEmail == "" && !isAgentActor(ctx) {
		s.logger.WarnContext(ctx, "skipping claude hook persistence without user email",
			attr.SlogEvent("claude_hook_persist_no_user_email"),
			attr.SlogHookSource("claude"),
			attr.SlogHookEvent(payload.HookEventName),
			attr.SlogGenAIConversationID(conv.PtrValOr(payload.SessionID, "")),
		)
		return
	}

	// Resolve the owning user from email only when it isn't already known. A
	// personal account's email won't resolve, but mergeClaudeAuthContextMetadata
	// may have already supplied the owner via the device bridge — don't discard
	// it by re-resolving from the (non-resolving) personal email.
	if metadata.UserID == "" && metadata.UserEmail != "" {
		metadata.UserID = s.resolveUserByEmail(ctx, metadata.UserEmail, metadata.GramOrgID)
	}

	// The chat upsert persists the working directory for session portability;
	// legacy Claude events carry it on every hook payload.
	if cwd := strings.TrimSpace(conv.PtrValOr(payload.Cwd, "")); cwd != "" {
		metadata.Cwd = cwd
	}

	if isConversationEvent(payload.HookEventName) {
		if err := s.persistConversationEvent(ctx, payload, metadata); err != nil {
			s.logHookPersistFailure(ctx, "conversation event", err)
		}
	} else {
		if err := s.persistToolCallEvent(ctx, payload, metadata); err != nil {
			s.logHookPersistFailure(ctx, "tool call event", err)
		}
	}
}

// errSessionMetadataOtherProject reports cached session metadata that another
// organization or project seeded under the same client-reported session id.
var errSessionMetadataOtherProject = errors.New("session metadata belongs to another project")

// errSessionMetadataUnauthenticated reports a session metadata read with no authenticated project.
var errSessionMetadataUnauthenticated = errors.New("session metadata read without an authenticated project")

// getSessionMetadata returns the cached metadata for a session when it belongs to the caller's org and project.
func (s *Service) getSessionMetadata(ctx context.Context, sessionID string) (SessionMetadata, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return SessionMetadata{}, fmt.Errorf("get session metadata: %w", errSessionMetadataUnauthenticated)
	}
	var metadata SessionMetadata
	err := s.cache.Get(ctx, sessionCacheKey(sessionID), &metadata)
	if err != nil {
		return SessionMetadata{}, fmt.Errorf("get session metadata: %w", err)
	}
	if metadata.GramOrgID != authCtx.ActiveOrganizationID || metadata.ProjectID != authCtx.ProjectID.String() {
		return SessionMetadata{}, fmt.Errorf("get session metadata: %w", errSessionMetadataOtherProject)
	}
	return metadata, nil
}

// cacheSessionMetadata stores a session's cached identity unless another org or
// project already holds it. The first write claims the session atomically;
// later writes update only a same-project entry.
func (s *Service) cacheSessionMetadata(ctx context.Context, metadata SessionMetadata) error {
	key := sessionCacheKey(metadata.SessionID)
	conditional, ok := s.cache.(cache.ConditionalCache)
	if !ok {
		return errors.New("cache session metadata: cache does not support conditional writes")
	}
	claimed, err := conditional.SetIfAbsent(ctx, key, metadata, sessionMetadataTTL)
	if err != nil {
		return fmt.Errorf("claim session metadata: %w", err)
	}
	if claimed {
		return nil
	}
	var existing SessionMetadata
	if err := s.cache.Get(ctx, key, &existing); err != nil {
		return fmt.Errorf("read existing session metadata: %w", err)
	}
	if existing.ProjectID != "" && (existing.GramOrgID != metadata.GramOrgID || existing.ProjectID != metadata.ProjectID) {
		return fmt.Errorf("cache session metadata: %w", errSessionMetadataOtherProject)
	}
	if err := s.cache.Set(ctx, key, metadata, sessionMetadataTTL); err != nil {
		return fmt.Errorf("cache session metadata: %w", err)
	}
	return nil
}

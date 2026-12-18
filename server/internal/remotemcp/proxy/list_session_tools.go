package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

// ListSessionTools lists tools on the execution session without negotiating or
// closing a session. An absent session ID stays absent on every page.
func (p *Proxy) ListSessionTools(ctx context.Context, userReq *http.Request) ([]*mcp.Tool, error) {
	ctx, cancel := context.WithTimeout(ctx, p.NonStreamingTimeout)
	defer cancel()
	for _, key := range []string{McpSessionIDHeader, "MCP-Protocol-Version"} {
		if len(userReq.Header.Values(key)) > 1 {
			return nil, fmt.Errorf("list tools: ambiguous %s", key)
		}
	}
	listing := p.newUpstreamListing(userReq)
	// Before a page has selected an agent, the normal transport may recover
	// from a gateway refusal or renew a rejected credential. Never move an
	// existing pin, and don't ask a retry hook to replace a successful page.
	if retry := listing.proxy.UpstreamResponseRetryer; retry != nil && p.Identity.TunneledMCPServerID != "" {
		listing.proxy.UpstreamResponseRetryer = func(ctx context.Context, resp *http.Response) (*UpstreamResponseRetry, error) {
			if resp.StatusCode == http.StatusOK || slices.ContainsFunc(p.Headers, func(h ConfiguredHeader) bool {
				return strings.EqualFold(h.Name, wire.HeaderTunnelAgentSession)
			}) {
				return nil, nil
			}
			return retry(ctx, resp)
		}
	}
	tools, err := listing.listTools(ctx, listing.sessionPage)
	if err != nil {
		return nil, err
	}
	if p.Identity.TunneledMCPServerID != "" {
		p.RemoteURL = listing.proxy.RemoteURL
		p.Headers = listing.proxy.Headers
		p.AuthorizationOverride = listing.proxy.AuthorizationOverride
		selection, _ := ctx.Value(sessionToolKey{}).(sessionTool)
		p.UpstreamResponseRetryer = p.verifiedCredentialRetry(userReq, selection, tools)
	}
	return tools, nil
}

// credentialRetryOnly permits a call-only credential challenge without
// allowing the retry to change the verified gateway or agent.
func credentialRetryOnly(retry UpstreamResponseRetryer) UpstreamResponseRetryer {
	if retry == nil {
		return nil
	}
	return func(ctx context.Context, resp *http.Response) (*UpstreamResponseRetry, error) {
		if resp.StatusCode != http.StatusUnauthorized {
			return nil, nil
		}
		next, err := retry(ctx, resp)
		if err != nil || next == nil {
			return nil, err
		}
		if next.RemoteURL != "" || next.Headers != nil || next.AuthorizationOverride == "" {
			return nil, nil
		}
		return next, nil
	}
}

type sessionToolKey struct{}

type sessionTool struct {
	name string
	meta mcp.Meta
}

// WithSessionTool identifies the tool whose annotations authorize dispatch
// and the client metadata needed to list it on stateless MCP servers.
func WithSessionTool(ctx context.Context, name string, meta mcp.Meta) context.Context {
	return context.WithValue(ctx, sessionToolKey{}, sessionTool{name: name, meta: meta})
}

// A replacement bearer can see different tools on the same agent. Only replay
// when the exact tool still has the annotations that passed authorization.
func (p *Proxy) verifiedCredentialRetry(req *http.Request, selection sessionTool, tools []*mcp.Tool) UpstreamResponseRetryer {
	retry := credentialRetryOnly(p.UpstreamResponseRetryer)
	if retry == nil || selection.name == "" {
		return nil
	}
	original := UniqueSessionTool(tools, selection.name)
	if original == nil {
		return nil
	}
	return func(ctx context.Context, resp *http.Response) (*UpstreamResponseRetry, error) {
		next, err := retry(ctx, resp)
		if err != nil || next == nil {
			return nil, err
		}
		verifier := p.ForwardingCopy()
		verifier.UpstreamResponseRetryer = nil
		verifier.AuthorizationOverride = next.AuthorizationOverride
		refreshed, err := verifier.ListSessionTools(WithSessionTool(ctx, selection.name, selection.meta), req)
		if err != nil {
			return nil, nil
		}
		current := UniqueSessionTool(refreshed, selection.name)
		if current == nil || !reflect.DeepEqual(original.Annotations, current.Annotations) {
			return nil, nil
		}
		return next, nil
	}
}

// UniqueSessionTool returns the exact named tool, or nil if absent or ambiguous.
func UniqueSessionTool(tools []*mcp.Tool, name string) *mcp.Tool {
	var match *mcp.Tool
	for _, tool := range tools {
		if tool == nil || tool.Name != name {
			continue
		}
		if match != nil {
			return nil
		}
		match = tool
	}
	return match
}

func (t *upstreamListingTransport) sessionPage(ctx context.Context, params *mcp.ListToolsParams) (*mcp.ListToolsResult, error) {
	if version := t.userReq.Header.Get(mcpversions.HTTPHeader); version == mcpversions.Version20260728 {
		params.Meta = mcp.Meta{mcp.MetaKeyProtocolVersion: version}
		selection, _ := ctx.Value(sessionToolKey{}).(sessionTool)
		for _, key := range []string{mcp.MetaKeyClientInfo, mcp.MetaKeyClientCapabilities} {
			if value, ok := selection.meta[key]; ok {
				params.Meta[key] = value
			}
		}
	}
	id := uuid.NewString()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": mcpversions.MethodToolsList, "params": params})
	if err != nil {
		return nil, fmt.Errorf("encode listing request: %w", err)
	}
	req := t.userReq.Clone(ctx)
	req.Method = http.MethodPost
	req.Header.Del("Last-Event-ID")
	stripMirroredArguments(req.Header)
	req.Header.Set("Mcp-Method", mcpversions.MethodToolsList)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	validate := func(sent *http.Request) error {
		for _, key := range []string{McpSessionIDHeader, "MCP-Protocol-Version"} {
			if !slices.Equal(sent.Header.Values(key), req.Header.Values(key)) {
				return fmt.Errorf("listing request changed %s", key)
			}
		}
		return nil
	}
	resp, err := t.send(req, body, req.Header, validate, req.Header.Get(McpSessionIDHeader) != "")
	if err != nil {
		return nil, err
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listing returned status %d", resp.StatusCode)
	}
	// Only initialization establishes a session. Ignore an unsolicited ID
	// on a sessionless listing; never adopt it for pagination or dispatch.
	ids := resp.Header.Values(McpSessionIDHeader)
	if len(ids) > 1 || (len(ids) == 1 && req.Header.Get(McpSessionIDHeader) != "" && ids[0] != req.Header.Get(McpSessionIDHeader)) {
		return nil, errors.New("listing response changed MCP session")
	}

	if t.proxy.Identity.TunneledMCPServerID != "" {
		if err := t.proxy.pinListingAgent(resp.Header); err != nil {
			return nil, err
		}
		t.proxy.UpstreamResponseRetryer = nil
	}
	return readSessionPage(resp, id, t.maxResponseBytes)
}

func (p *Proxy) pinListingAgent(header http.Header) error {
	ids := header.Values(wire.HeaderTunnelAgentSession)
	if len(ids) != 1 || strings.TrimSpace(ids[0]) == "" || strings.Contains(ids[0], ",") {
		return errors.New("listing did not identify one tunnel agent")
	}
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, wire.HeaderTunnelAgentSession) {
			if h.StaticValue != ids[0] {
				return errors.New("listing changed tunnel agent")
			}
			return nil
		}
	}
	p.Headers = append(p.Headers, ConfiguredHeader{
		Name: wire.HeaderTunnelAgentSession, StaticValue: ids[0],
		IsRequired: true, IsSecret: false, ValueFromRequestHeader: "",
	})
	return nil
}

func readSessionPage(resp *http.Response, id string, maxBytes int64) (*mcp.ListToolsResult, error) {
	var result mcp.ListToolsResult
	decode := func(data []byte) error {
		if err := ValidateStrictJSONRPCBody(data); err != nil {
			return fmt.Errorf("invalid listing message: %w", err)
		}
		msg, err := jsonrpc.DecodeMessage(data)
		if err != nil {
			return fmt.Errorf("decode listing message: %w", err)
		}
		reply, ok := msg.(*jsonrpc.Response)
		if !ok {
			// SSE can carry notifications before the response.
			return nil
		}
		if reply.ID.Raw() != id {
			return errors.New("listing response ID mismatch")
		}
		if reply.Error != nil {
			return errors.New("upstream returned a tools/list error")
		}
		if err := json.Unmarshal(reply.Result, &result); err != nil {
			return fmt.Errorf("decode listing result: %w", err)
		}
		if result.Tools == nil {
			return errors.New("missing tools array in listing response")
		}
		return nil
	}
	if isEventStream(resp.Header) {
		// Stop at the reply even if the server keeps the stream open.
		done := errors.New("listing reply received")
		err := forEachSSEEvent(resp.Body, maxBytes, func(_, data, _ []byte) error {
			if len(data) == 0 {
				return nil
			}
			if err := decode(data); err != nil {
				return err
			}
			if result.Tools != nil {
				return done
			}
			return nil
		})
		if err != nil && !errors.Is(err, done) {
			return nil, fmt.Errorf("read listing stream: %w", err)
		}
	} else {
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read listing response: %w", err)
		}
		if err := decode(data); err != nil {
			return nil, err
		}
	}
	if result.Tools == nil {
		return nil, errors.New("missing tools/list result")
	}
	return &result, nil
}

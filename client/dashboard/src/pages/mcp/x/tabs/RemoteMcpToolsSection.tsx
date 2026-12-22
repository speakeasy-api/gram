import { PlugZap, RefreshCw, TriangleAlert } from "lucide-react";
import { InspectState } from "../../inspect/InspectState";
import { Button } from "@/components/ui/Button";
import { Text } from "@/components/ui/Text";
import { handleError, toError } from "@/lib/errors";
import { DEFAULT_MODEL } from "@/lib/models";
import { InspectChat } from "@/pages/mcp/inspect-chat/InspectChat";
import { getServerURL } from "@/lib/utils";
import { QueryErrorResetBoundary } from "@tanstack/react-query";
import { useMemo, type ReactNode } from "react";
import { ErrorBoundary, type FallbackProps } from "react-error-boundary";
import { Link } from "react-router";
import { InspectWorkbench } from "../../inspect/InspectWorkbench";
import { runMcpTool } from "../../inspect/runMcpTool";
import type { InspectTool } from "../../inspect/types";
import { useToolHealth } from "../../inspect/useToolHealth";
import { DriftNotice } from "../../inspect/DriftNotice";
import { computeDrift } from "./toolMetadataSync";
import { useRemoteMcpToolConnection } from "./useRemoteMcpToolConnection";

type RemoteMcpToolsSectionProps = {
  /** The Speakeasy-proxied MCP URL to connect to; undefined while endpoints load. */
  mcpUrl: string | undefined;
  /** True while the server address / endpoints are still resolving. */
  isResolvingUrl: boolean;
  /** The mcp_server id, used to mint the inbound session JWT. */
  mcpServerId: string | undefined;
  /**
   * The server's user_session_issuer id, if it has one. Doubles as the
   * issuer-gated flag and keys the minted JWT, so relinking the server to a
   * different issuer discards the token bound to the old one.
   */
  userSessionIssuerId: string | undefined;
  /**
   * The backing remote_mcp_server id, when there is one. Only remote-backed
   * servers carry tool metadata — the API rejects toolset-backed ones.
   */
  remoteMcpServerId?: string;
  /** Disabled servers cannot serve MCP requests. */
  isDisabled: boolean;
  /** Where a disabled server is turned back on. */
  availabilityHref?: string;
  /**
   * Deep link to the server's Authentication settings section. Surfaced when a
   * server with no authentication configured fails to list its tools.
   */
  authSettingsHref?: string;
  /** Where blocked tools' role rules are changed. */
  accessHref?: string;
  /**
   * Speakeasy-origin endpoint slug. Custom-domain slugs are a different namespace
   * and must not be used to build the first-party connect URL.
   */
  platformSlug?: string;
  /** Set when the backend is a tunnel. Public tunnels have no Connect route. */
  tunneledMcpServerId?: string;
  visibility?: string;
};

/**
 * Inspect for one MCP server: the tools this viewer's agents get, why any are
 * missing, and a panel to run one or chat with the server.
 *
 * For issuer-gated servers, Connect takes this tab through OAuth consent and
 * returns with the grant needed to list tools. Without a supported sign-in
 * target, point users to authentication settings instead.
 *
 * Expected fetch failures render inline. The surrounding ErrorBoundary is the
 * defensive layer for unexpected render-time throws.
 */
export function RemoteMcpToolsSection(
  props: RemoteMcpToolsSectionProps,
): JSX.Element {
  if (props.isDisabled) {
    return (
      <StateNotice
        message="This server is turned off, so agents can't reach its tools."
        action={
          props.availabilityHref ? (
            <Button asChild>
              <Link to={props.availabilityHref}>
                <Button.Text>Turn on in settings</Button.Text>
              </Link>
            </Button>
          ) : undefined
        }
      />
    );
  }

  return (
    <QueryErrorResetBoundary>
      {({ reset }) => (
        <ErrorBoundary
          onReset={reset}
          fallbackRender={(fallbackProps) => (
            <RemoteMcpToolsErrorFallback
              {...fallbackProps}
              isIssuerGated={!!props.userSessionIssuerId}
              authSettingsHref={props.authSettingsHref}
            />
          )}
        >
          <RemoteMcpToolsSectionInner {...props} />
        </ErrorBoundary>
      )}
    </QueryErrorResetBoundary>
  );
}

function RemoteMcpToolsErrorFallback({
  error: rawError,
  resetErrorBoundary,
  isIssuerGated,
  authSettingsHref,
}: FallbackProps & {
  isIssuerGated: boolean;
  authSettingsHref?: string;
}): JSX.Element {
  const error = toError(rawError);
  handleError(error, { silent: true });

  // A server with no authentication configured usually can't list its tools.
  // Retry stays available since a public upstream can land here on a blip.
  if (!isIssuerGated) {
    return (
      <StateNotice
        message={unconfiguredAuthMessage}
        authSettingsHref={authSettingsHref}
        onRetry={resetErrorBoundary}
      />
    );
  }
  return (
    <StateNotice
      message="Something went wrong loading this server's tools."
      onRetry={resetErrorBoundary}
    />
  );
}

const unconfiguredAuthMessage =
  "This server has no authentication configured yet. Set up an Authorization Server so its tools can be listed.";

const unavailableConnectMessage =
  "Connect isn't available for this server. Review its authentication settings.";

function RemoteMcpToolsSectionInner({
  mcpUrl,
  isResolvingUrl,
  mcpServerId,
  userSessionIssuerId,
  remoteMcpServerId,
  authSettingsHref,
  accessHref,
  platformSlug,
  tunneledMcpServerId,
  visibility,
}: RemoteMcpToolsSectionProps): JSX.Element {
  const connection = useRemoteMcpToolConnection({
    mcpUrl,
    mcpServerId,
    userSessionIssuerId,
    remoteMcpServerId,
    platformSlug,
    tunneledMcpServerId,
    visibility,
    chatSession: true,
    inspectOAuth: true,
  });
  const {
    tools: listed,
    metadataByTool,
    needsAuth,
    isError,
    isIssuerGated,
    refetch,
    connect,
    isConnecting,
    sync,
    isSyncing,
    canWrite,
    connectUrl,
    headers,
  } = connection;
  const { healthFor, isLoading: isHealthLoading } = useToolHealth({
    mcpServerId,
  });

  // Alphabetical, whatever order the server (hosted or remote) lists them in.
  const tools = useMemo<InspectTool[]>(
    () =>
      Object.entries(listed ?? {})
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([name, tool]) => ({
          name,
          description: tool.description,
          inputSchema: tool.inputSchema,
          annotations: tool.annotations,
          stored: metadataByTool[name],
          unavailable: tool.unavailable
            ? { reason: tool.unavailableReason }
            : undefined,
        })),
    [listed, metadataByTool],
  );

  const loading = isResolvingUrl || connection.loading;

  // Sync is for admins correcting an existing record. An empty record fills in
  // as soon as the server's tools are listed, so there is nothing to offer yet.
  const canOfferSync =
    !!(remoteMcpServerId || tunneledMcpServerId) &&
    canWrite &&
    Object.keys(metadataByTool).length > 0;
  const drift = useMemo(
    () => (canOfferSync && listed ? computeDrift(listed, metadataByTool) : []),
    [canOfferSync, listed, metadataByTool],
  );

  const usable = tools.filter((tool) => !tool.unavailable).length;
  // Only a signed-in session can be replaced. When the server refuses it, the
  // connect prompt below already starts a new one.
  const reconnect =
    isIssuerGated && headers && !needsAuth ? connect : undefined;
  const lens = (
    <div className="flex items-center justify-between gap-4">
      <Text className="text-base">
        What <span className="font-medium">you</span> get from this server
        {!loading && listed ? (
          <span className="text-muted-foreground">
            {" "}
            · {usable} of {tools.length} {tools.length === 1 ? "tool" : "tools"}
          </span>
        ) : null}
      </Text>
      {reconnect ? (
        <Button
          variant="secondary"
          size="sm"
          onClick={reconnect}
          disabled={isConnecting}
        >
          <Button.LeftIcon>
            <RefreshCw className="size-3.5" aria-hidden />
          </Button.LeftIcon>
          <Button.Text>Reconnect</Button.Text>
        </Button>
      ) : null}
    </div>
  );

  let state: ReactNode;
  if (needsAuth && connect) {
    state = <ConnectPrompt onConnect={connect} />;
  } else if (needsAuth) {
    // A 401 with no connect target used to open the first-party connect route
    // anyway, which returns a bare not_found document. Point at settings.
    state = (
      <StateNotice
        message={
          isIssuerGated ? unavailableConnectMessage : unconfiguredAuthMessage
        }
        authSettingsHref={authSettingsHref}
        onRetry={refetch}
      />
    );
  } else if (isError) {
    state = (
      <StateNotice
        message="Couldn't connect to this server to list its tools."
        onRetry={refetch}
      />
    );
  } else if (listed && tools.length === 0) {
    state = <StateNotice message="This server didn't advertise any tools." />;
  }

  const canChat = !!mcpServerId && !needsAuth && !isError && !!listed;
  // The chat prefers the Speakeasy origin. A server reachable only on a
  // custom domain chats at the address Inspect resolved for it.
  const chatUrl = platformSlug
    ? `${getServerURL()}/mcp/${encodeURIComponent(platformSlug)}`
    : mcpUrl;

  return (
    <InspectWorkbench
      lens={lens}
      tools={tools}
      isLoading={loading}
      state={state}
      notice={
        !loading && drift.length > 0 ? (
          <DriftNotice drift={drift} onSync={sync} isSyncing={isSyncing} />
        ) : undefined
      }
      healthFor={healthFor}
      isHealthLoading={isHealthLoading}
      accessHref={accessHref}
      runTool={
        connectUrl
          ? (tool, args) =>
              runMcpTool({ url: connectUrl, headers, name: tool.name, args })
          : undefined
      }
      chat={
        canChat && chatUrl ? (
          // Reuses this tab's endpoint and access token.
          <InspectChat
            mcpUrl={chatUrl}
            gatewayToken={headers?.Authorization?.replace(/^Bearer /, "")}
            model={DEFAULT_MODEL}
          />
        ) : undefined
      }
    />
  );
}

function ConnectPrompt({ onConnect }: { onConnect: () => void }): JSX.Element {
  return (
    <InspectState
      icon={PlugZap}
      heading="Sign in to see this server's tools"
      description="Connect your own account, as an agent would. Speakeasy then saves the tool list for this project, so roles can use it."
      action={
        <Button onClick={onConnect}>
          <Button.Text>Connect account</Button.Text>
        </Button>
      }
    />
  );
}

function StateNotice({
  message,
  authSettingsHref,
  onRetry,
  action,
}: {
  message: string;
  authSettingsHref?: string;
  onRetry?: () => void;
  /** Replaces the default authentication and retry actions. */
  action?: ReactNode;
}): JSX.Element {
  return (
    <InspectState
      icon={TriangleAlert}
      tone="warning"
      heading={message}
      action={
        action ??
        (authSettingsHref || onRetry ? (
          <>
            {authSettingsHref ? (
              <Button asChild>
                <Link to={authSettingsHref}>
                  <Button.Text>Configure authentication</Button.Text>
                </Link>
              </Button>
            ) : null}
            {onRetry ? (
              <Button variant="secondary" onClick={onRetry}>
                <Button.Text>Try again</Button.Text>
              </Button>
            ) : null}
          </>
        ) : undefined)
      }
    />
  );
}

import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { useState } from "react";
import { ListRestart } from "lucide-react";
import { useNavigate } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import type { McpServer } from "@gram/client/models/components/mcpserver";
import { SettingsSection } from "@/components/detail/settings-section";
import { Button } from "@/components/ui/Button";
import { useSdkClient } from "@/contexts/Sdk";
import { invalidateMcpServerQueries } from "@/lib/mcp-server-visibility";
import { clearProviderProgress } from "@/pages/mcp/x/setup/provider-setup";
import { mcpServerRouteParam } from "@/lib/sources";
import { useRoutes } from "@/routes";
import { ServerControlRow } from "./ServerControlRow";

/**
 * Reopens guided setup on a server whose setup is marked done, at its first
 * step. Saved credentials and the connection stay as they are; the done mark
 * and this tab's saved Setup progress clear. The Settings page decides when it
 * shows: guided setup marked done, for people who can edit the server.
 */
export function RestartSetupSection({
  mcpServer,
}: {
  mcpServer: McpServer;
}): JSX.Element {
  const sdk = useSdkClient();
  const isSupportSession = useIsSupportSession();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const routes = useRoutes();
  const [pending, setPending] = useState(false);

  const restart = async () => {
    if (isSupportSession) return;
    setPending(true);
    try {
      await sdk.mcpServers.setSetupGuideCompleted({
        setSetupGuideCompletedRequestBody: {
          id: mcpServer.id,
          completed: false,
        },
      });
    } catch {
      toast.error("Unable to restart setup. Try again.");
      setPending(false);
      return;
    }
    // Setup restores the last step it saved; start again from the first.
    clearProviderProgress(mcpServer.id);
    // Setup reads the done mark when it opens, so refresh it before going.
    // The restart is saved; a failed refresh only leaves the cache stale.
    await invalidateMcpServerQueries(queryClient).catch(() => {});
    await navigate(
      routes.mcp.details.setup.href(mcpServerRouteParam(mcpServer)),
    );
  };

  return (
    <SettingsSection>
      <SettingsSection.Header>
        <SettingsSection.Title>Guided setup</SettingsSection.Title>
      </SettingsSection.Header>
      <SettingsSection.Panel>
        <SettingsSection.Body>
          <ServerControlRow
            title="Restart setup"
            description={
              isSupportSession
                ? "Guided setup cannot be restarted during a support session."
                : "Walk through this server’s guided setup again. Saved credentials and the connection stay in place until you change them."
            }
          >
            <Button
              variant="secondary"
              disabled={pending || isSupportSession}
              onClick={() => void restart()}
            >
              <Button.LeftIcon>
                <ListRestart className="h-4 w-4" />
              </Button.LeftIcon>
              <Button.Text>
                {pending ? "Restarting…" : "Restart setup"}
              </Button.Text>
            </Button>
          </ServerControlRow>
        </SettingsSection.Body>
      </SettingsSection.Panel>
    </SettingsSection>
  );
}

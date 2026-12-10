import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { RequireScope } from "@/components/require-scope";
import * as authz from "@/lib/authz.gen";
import { useRoutes } from "@/routes";
import type { RemoteMcpServer } from "@gram/client/models/components/remotemcpserver.js";
import type { RemoteMcpServerUpgrade } from "@gram/client/models/components/remotemcpserverupgrade.js";
import { useGetRemoteMcpServer } from "@gram/client/react-query/getRemoteMcpServer.js";
import { useUpgradeRemoteMcpServerMutation } from "@gram/client/react-query/upgradeRemoteMcpServer.js";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";
import { toast } from "sonner";
import { invalidateRemoteMcpSourceViews } from "./settings/sections/sourceInvalidation";

/**
 * Tells admins when the catalogue entry this server was installed from has a
 * newer default version. The server decides whether the upgrade can be done
 * in place; when it can't, the banner explains why and points at the catalog,
 * since the only way onto that version is a fresh install.
 */
export function RemoteMcpUpgradeBanner({
  remoteMcpServerId,
}: {
  remoteMcpServerId: string;
}): JSX.Element | null {
  const remote = useGetRemoteMcpServer({ id: remoteMcpServerId }, undefined, {
    throwOnError: false,
  });
  const server = remote.data;
  if (!server?.upgrade) return null;
  // Keyed by server so an open confirmation never carries over to another
  // server's page, for example after Back to a cached overview.
  return <UpgradeAlert key={server.id} server={server} />;
}

function UpgradeAlert({ server }: { server: RemoteMcpServer }): JSX.Element {
  const routes = useRoutes();
  const queryClient = useQueryClient();
  // The offer the admin opened the dialog on. A background refetch can
  // replace server.upgrade, but the dialog keeps showing, and confirms, what
  // the admin reviewed.
  const [reviewed, setReviewed] = useState<RemoteMcpServerUpgrade | null>(null);
  // The toast and refresh live in the hook's own onSuccess, which runs even
  // if the refresh removes the banner before the per-call callback would.
  // The refresh isn't awaited, so the dialog closes as soon as the write
  // succeeds rather than waiting on slow refetches.
  const upgradeMutation = useUpgradeRemoteMcpServerMutation({
    onSuccess: (_data, variables) => {
      toast.success(
        `Upgraded to version ${variables.request.upgradeServerRequestBody.toVersion}`,
      );
      void invalidateRemoteMcpSourceViews(queryClient);
    },
  });
  // Checked by the caller; narrowed again for the closures below.
  const upgrade = server.upgrade!;

  const current = server.catalogueVersion
    ? `This server is on version ${server.catalogueVersion}. `
    : "";

  const confirm = () => {
    if (!reviewed) return;
    upgradeMutation.mutate(
      {
        request: {
          upgradeServerRequestBody: {
            id: server.id,
            toVersion: reviewed.version,
          },
        },
      },
      { onSuccess: () => setReviewed(null) },
    );
  };

  if (!upgrade.selfServe) {
    return (
      <Alert variant="info" title="Upgrade available">
        <p>
          {current}Version {upgrade.version} is available in the catalog.{" "}
          {/* The server's reason already says to reinstall. */}
          {upgrade.reason ??
            "This server can't be upgraded in place, so reinstall it from the catalog to use the new version."}
        </p>
        <p className="mt-1">
          <Link className="underline" to={routes.mcp.catalog.href()}>
            Open the catalog
          </Link>
        </p>
      </Alert>
    );
  }

  return (
    <Alert variant="info" title="Upgrade available">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p>
          {current}Version {upgrade.version} is available in the catalog.
        </p>
        <RequireScope
          check={authz.mcpServers(server.projectId).write()}
          level="component"
        >
          <Button
            variant="secondary"
            size="sm"
            onClick={() => setReviewed(upgrade)}
          >
            <Button.Text>Upgrade</Button.Text>
          </Button>
        </RequireScope>
      </div>
      <ConfirmDialog
        open={reviewed !== null}
        onOpenChange={(next) => {
          if (next) return;
          setReviewed(null);
          upgradeMutation.reset();
        }}
        title={`Upgrade to version ${reviewed?.version ?? upgrade.version}?`}
        description={
          reviewed?.reconnectRequired
            ? `The server's URL changes to ${reviewed.url ?? "the new version's URL"}. Anyone who signed in through the old URL may need to sign in again.`
            : "The server keeps its URL and sign-in settings, so connected clients stay signed in."
        }
        confirmLabel="Upgrade"
        pendingLabel="Upgrading…"
        confirmVariant="primary"
        onConfirm={confirm}
        isPending={upgradeMutation.isPending}
        error={upgradeMutation.error?.message}
      />
    </Alert>
  );
}

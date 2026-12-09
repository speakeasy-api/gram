import { InputDialog } from "@/components/input-dialog";
import { useSdkClient, useSlugs } from "@/contexts/Sdk";
import { createDefaultGatewayEndpoint } from "@/lib/mcpEndpoints";
import { useRoutes } from "@/routes";
import { invalidateAllMcpEndpoints } from "@gram/client/react-query/mcpEndpoints.js";
import { invalidateAllMetaMcpServers } from "@gram/client/react-query/metaMcpServers.js";
import { invalidateAllGrants } from "@gram/client/react-query/grants.js";
import { useQueryClient } from "@tanstack/react-query";
import { useState, type JSX } from "react";
import { toast } from "sonner";
import { NewServerAccessSection } from "./NewServerAccessSection";
import { accessFailureMessage, useNewServerAccess } from "./useNewServerAccess";

/**
 * Mounted only while open, so the Access section's preview is read when
 * someone is about to create a gateway rather than on every visit to the page.
 */
export function CreateGatewayDialog({
  onClose,
}: {
  onClose: () => void;
}): JSX.Element {
  const routes = useRoutes();
  const client = useSdkClient();
  const queryClient = useQueryClient();
  const { orgSlug } = useSlugs();
  const [name, setName] = useState("");
  const access = useNewServerAccess();

  // Creation is two calls: the gateway, then its default address. The address
  // is best-effort (createDefaultGatewayEndpoint warns rather than throwing),
  // so a failure there still lands the user on a usable gateway page.
  const create = async () => {
    const gateway = await client.metaMcp.create({
      createMetaMcpServerForm: {
        name,
        creatorConnects: access.creatorConnects,
      },
    });

    if (orgSlug) {
      await createDefaultGatewayEndpoint(
        client,
        gateway.id,
        gateway.name,
        orgSlug,
      );
    }

    const shared = await access.applyTo(gateway.id);
    if (shared.status === "failed") {
      toast.error(accessFailureMessage(shared), { duration: 12000 });
    }

    // Only the lists on screen refetch now; the rest refetch when next shown.
    // Refetching every cached list re-read each project's gateways once the
    // role editor had loaded them. Grants refetch because creating the gateway
    // gave its creator Manage on it, which its Settings tab checks; that
    // refetch is not awaited so a slow grants call never holds the dialog.
    void invalidateAllGrants(queryClient);
    await Promise.all([
      invalidateAllMetaMcpServers(queryClient),
      invalidateAllMcpEndpoints(queryClient),
    ]);
    toast.success(`Gateway "${gateway.name}" created`);
    routes.mcp.gateway.overview.goTo(gateway.id);
  };

  return (
    <InputDialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      title="Create gateway"
      description="One MCP endpoint fronting a set of MCP servers. Add members after creating it."
      submitButtonText="Create"
      // The dialog's own onSubmit keeps it open and its button disabled until
      // the gateway, its address and the refreshed lists are done, so a slow
      // create can't be submitted twice.
      onSubmit={create}
      submitDisabled={!access.validation.ok}
      inputs={{
        label: "Gateway name",
        placeholder: "My Gateway",
        value: name,
        onChange: setName,
        validate: (value) => value.length > 0 && value.length <= 40,
        hint: (value) => (
          <div className="flex w-full justify-between">
            <p className="text-destructive">
              {value.length > 40 && "Must be 40 characters or less"}
            </p>
            <p>{value.length}/40</p>
          </div>
        ),
      }}
    >
      {(pending) => (
        <NewServerAccessSection
          access={access}
          serverName={name.trim() || "the gateway"}
          disabled={pending}
        />
      )}
    </InputDialog>
  );
}

import { SettingsSection } from "@/components/page-templates";
import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import { Skeleton } from "@/components/ui/Skeleton";
import { Stack } from "@/components/ui/Stack";
import { Switch } from "@/components/ui/Switch";
import { Text } from "@/components/ui/Text";
import { useOrganization } from "@/contexts/Auth";
import { useIsCurrentOrganization } from "@/hooks/useIsCurrentOrganization";
import { useRBAC } from "@/hooks/useRBAC";
import { handleAPIError } from "@/lib/errors";
import type { PublicSecretServer } from "@gram/client/models/components/publicsecretserver.js";
import { FeatureName } from "@gram/client/models/components/setproductfeaturerequestbody.js";
import { useFeaturesSetMutation } from "@gram/client/react-query/featuresSet.js";
import {
  invalidateAllProductFeatures,
  queryKeyProductFeatures,
  type ProductFeaturesQueryData,
  useProductFeatures,
} from "@gram/client/react-query/productFeatures.js";
import { usePublicSecretServers } from "@gram/client/react-query/publicSecretServers.js";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { toast } from "sonner";

const PUBLIC_SECRET_SERVERS_SETTING =
  "Block public MCP servers that use stored secrets";

/**
 * The organization setting that stops public MCP servers from using stored
 * secrets. One section on the Network Access page.
 */
export function PublicSecretServersSection(): JSX.Element {
  const organization = useOrganization();
  return (
    <PublicSecretServersSectionInner
      key={organization.id}
      organizationId={organization.id}
    />
  );
}

function PublicSecretServersSectionInner({
  organizationId,
}: {
  organizationId: string;
}): JSX.Element {
  const { hasScope } = useRBAC();
  const isAdmin = hasScope("org:admin");
  const features = useProductFeatures({ organizationId }, undefined, {
    throwOnError: false,
  });
  const blocked = features.data?.publicSecretServersBlocked;

  return (
    <SettingsSection>
      <SettingsSection.Header>
        <SettingsSection.Title>Public MCP servers</SettingsSection.Title>
        <SettingsSection.Description>
          A public MCP server lets anyone with its URL use its tools, without
          signing in. If it uses your stored secrets, such as API keys saved in
          your environments or in a remote server&apos;s headers, they could
          call your APIs as you.
        </SettingsSection.Description>
      </SettingsSection.Header>
      <div className="border-border bg-card border p-4">
        <Stack direction="horizontal" justify="space-between" align="center">
          <Stack gap={1}>
            <Text variant="body" className="font-medium">
              {PUBLIC_SECRET_SERVERS_SETTING}
            </Text>
            <Text variant="body" className="text-muted-foreground text-sm">
              When on, public servers can't use stored secrets for people
              outside your organization, and a server that uses them can't be
              made public. People in your organization are not affected.
            </Text>
          </Stack>
          {features.isPending ? (
            <Skeleton className="h-5 w-9" />
          ) : blocked === undefined ? (
            <Text variant="body" className="text-muted-foreground text-sm">
              Couldn't load this setting.
            </Text>
          ) : isAdmin ? (
            <BlockSwitch organizationId={organizationId} blocked={blocked} />
          ) : (
            <RequireScope
              scope="org:admin"
              level="component"
              reason="Only organization admins can change this setting."
            >
              <Switch
                checked={blocked}
                onCheckedChange={() => undefined}
                disabled
                aria-label={PUBLIC_SECRET_SERVERS_SETTING}
              />
            </RequireScope>
          )}
        </Stack>
      </div>
    </SettingsSection>
  );
}

function BlockSwitch({
  organizationId,
  blocked,
}: {
  organizationId: string;
  blocked: boolean;
}): JSX.Element {
  const queryClient = useQueryClient();
  const isCurrentOrganization = useIsCurrentOrganization(organizationId);
  const [confirming, setConfirming] = useState<"block" | "allow" | null>(null);
  // When the turn-on dialog last opened. Only a check that finished after
  // this describes what turning the block on would stop.
  const [checkStartedAt, setCheckStartedAt] = useState(0);

  // Loaded only when the turn-on dialog opens, and again each time it opens,
  // so the dialog never describes an older state of the organization. The
  // server refuses the request if the session has moved to another
  // organization.
  const servers = usePublicSecretServers({ organizationId }, undefined, {
    enabled: false,
    throwOnError: false,
  });
  const checkServers = () => {
    setCheckStartedAt(Date.now());
    void servers.refetch();
  };

  const mutation = useFeaturesSetMutation({
    onSuccess: async (_, variables) => {
      const enabled = variables.request.setProductFeatureRequestBody.enabled;
      // The write was acknowledged, so show it even if the refresh below
      // fails. The key names this organization, so this is safe after an
      // organization switch too.
      queryClient.setQueryData<ProductFeaturesQueryData>(
        queryKeyProductFeatures({ organizationId }),
        (current) =>
          current && { ...current, publicSecretServersBlocked: enabled },
      );
      if (!isCurrentOrganization()) return;
      await invalidateAllProductFeatures(queryClient);
      if (!isCurrentOrganization()) return;
      setConfirming(null);
      toast.success(
        enabled
          ? "Public servers can no longer use stored secrets"
          : "Public servers can use stored secrets again",
      );
    },
    onError: (error) => {
      if (!isCurrentOrganization()) return;
      handleAPIError(error, "Failed to update the setting");
    },
  });

  const setBlocked = (next: boolean) =>
    mutation.mutate({
      request: {
        setProductFeatureRequestBody: {
          organizationId,
          featureName: FeatureName.PublicSecretServersBlocked,
          enabled: next,
        },
      },
    });

  const checked =
    !servers.isFetching &&
    servers.isSuccess &&
    servers.dataUpdatedAt >= checkStartedAt;
  const checkFailed =
    !servers.isFetching &&
    servers.isError &&
    servers.errorUpdatedAt >= checkStartedAt;
  const affected = checked ? (servers.data?.servers ?? []) : [];
  const affectedCount = affected.length;

  return (
    <>
      <Switch
        checked={blocked}
        onCheckedChange={(next) => {
          if (next) checkServers();
          setConfirming(next ? "block" : "allow");
        }}
        disabled={mutation.isPending}
        aria-label={PUBLIC_SECRET_SERVERS_SETTING}
      />
      <ConfirmDialog
        open={confirming === "block"}
        onOpenChange={(open) => {
          if (!open) setConfirming(null);
        }}
        title="Block public servers from using stored secrets?"
        description="People outside your organization can no longer use tools on public servers that need stored secrets. People in your organization are not affected."
        confirmLabel="Turn on"
        pendingLabel="Turning on…"
        confirmVariant="primary"
        isPending={mutation.isPending}
        onConfirm={() => setBlocked(true)}
        // Turning the block on is allowed only once a fresh check says what
        // it would stop.
        confirmDisabled={!checked}
        impact={
          checkFailed
            ? undefined
            : {
                isLoading: !checked,
                summary:
                  affectedCount === 0
                    ? "No public server uses stored secrets today. Nothing stops working."
                    : `${affectedCount} public ${affectedCount === 1 ? "server uses" : "servers use"} stored secrets. People outside your organization can no longer use the tools that need them.`,
                mcpServerNames: affected.map(serverLabel),
                namesLabel: "Public servers that use stored secrets:",
              }
        }
        error={
          checkFailed ? (
            <Stack gap={2}>
              <Text>
                Couldn&apos;t check which public servers use stored secrets.
                Turn the block on once the check works.
              </Text>
              <div>
                <Button variant="secondary" size="sm" onClick={checkServers}>
                  <Button.Text>Try again</Button.Text>
                </Button>
              </div>
            </Stack>
          ) : undefined
        }
      />
      <ConfirmDialog
        open={confirming === "allow"}
        onOpenChange={(open) => {
          if (!open) setConfirming(null);
        }}
        title="Let public servers use stored secrets?"
        description="Anyone with a public server's URL will be able to use its tools with your stored secrets, without signing in. They could call your APIs as you. Only do this if every public server's secrets are safe to share."
        confirmLabel="Turn off"
        pendingLabel="Turning off…"
        isPending={mutation.isPending}
        onConfirm={() => setBlocked(false)}
      />
    </>
  );
}

function serverLabel(server: PublicSecretServer): string {
  return `${server.name} (${server.projectName})`;
}

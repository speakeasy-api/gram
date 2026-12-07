import { RequireScope } from "@/components/require-scope";
import { Icon } from "@/components/ui/Icon";
import { useRBAC } from "@/hooks/useRBAC";
import {
  organizationGatewayMode,
  organizationGatewayModeLabel,
} from "@/pages/device-agent/organization-gateway-distribution";
import { useOrgRoutes } from "@/routes";
import { useDeviceAgentConfiguration } from "@gram/client/react-query/deviceAgentConfiguration.js";
import { Link } from "react-router";

const LINK_CLASS =
  "text-foreground underline decoration-border underline-offset-4 hover:decoration-foreground";

/**
 * One quiet line on the Organization Gateway page saying how the device agent
 * offers the gateway, with a link to the setting in the device agent's fleet
 * configuration, where it is saved. The fleet configuration is admin-only, so
 * anyone else sees the line greyed out, with the way to ask for access.
 */
export function DeviceAgentDistributionLine({
  organizationId,
}: {
  organizationId: string;
}): JSX.Element | null {
  const { hasScope, isLoading } = useRBAC();
  // Nothing is known about the viewer yet; don't flash the greyed line.
  if (isLoading) return null;
  if (hasScope("org:admin", organizationId)) {
    return <LoadedDeviceAgentDistributionLine />;
  }
  return (
    <RequireScope
      scope="org:admin"
      // Scoped to this organization, so a block on it is checked and the
      // access request names it.
      resourceId={organizationId}
      level="component"
      reason="Organization admin access is required to change how the device agent offers the gateway."
    >
      <DeviceAgentDistributionRow />
    </RequireScope>
  );
}

function LoadedDeviceAgentDistributionLine(): JSX.Element {
  const orgRoutes = useOrgRoutes();
  // A failed read leaves the mode out rather than failing the page.
  const { data } = useDeviceAgentConfiguration(undefined, undefined, {
    throwOnError: false,
  });
  return (
    <DeviceAgentDistributionRow
      modeLabel={
        data
          ? organizationGatewayModeLabel(organizationGatewayMode(data))
          : undefined
      }
      href={orgRoutes.deviceAgent.configuration.href()}
    />
  );
}

function DeviceAgentDistributionRow({
  modeLabel,
  href,
}: {
  /** Left out until the fleet configuration is read, or when it can't be. */
  modeLabel?: string;
  /** Left out for people who cannot change it: nothing navigates. */
  href?: string;
}): JSX.Element {
  const action = "Manage device agent distribution";
  return (
    <div className="text-muted-foreground mb-6 flex min-w-0 items-center gap-2 text-sm">
      <Icon name="laptop" className="size-3.5 shrink-0" />
      {modeLabel !== undefined && (
        <>
          <span>
            Device agent: <span className="text-foreground">{modeLabel}</span>
          </span>
          <span aria-hidden="true">·</span>
        </>
      )}
      {href ? (
        <Link to={href} className={LINK_CLASS}>
          {action}
        </Link>
      ) : (
        // A button, so the keyboard reaches the permission prompt the
        // greyed-out wrapper opens on click.
        <button type="button" className={LINK_CLASS} aria-haspopup="dialog">
          {action}
        </button>
      )}
    </div>
  );
}

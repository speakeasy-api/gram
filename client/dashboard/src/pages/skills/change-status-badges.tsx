import { Badge } from "@/components/ui/Badge";
import type { BadgeVariant } from "@/components/ui/lib/types";

const STATUS_VARIANTS: Record<string, BadgeVariant> = {
  open: "information",
  merged: "success",
  approved: "success",
};

/**
 * The stored status of a change request or a suggested edit, shown as it is
 * recorded: open, merged, closed, and so on. A status this page does not
 * know yet still shows, as a neutral badge.
 */
export function ChangeStatusBadge({ status }: { status: string }): JSX.Element {
  return (
    <Badge variant={STATUS_VARIANTS[status] ?? "neutral"}>
      {status.charAt(0).toUpperCase() + status.slice(1)}
    </Badge>
  );
}

/**
 * Marks an open change request written against a version that is no longer
 * the skill's current one. This is not a stored status: the request is still
 * open, but it cannot be merged until someone edits it.
 */
export function StaleBadge(): JSX.Element {
  return (
    <Badge
      variant="warning"
      tooltip="The skill changed after this was proposed. Edit the change to bring it up to date before merging."
    >
      Stale
    </Badge>
  );
}

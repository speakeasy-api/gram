import { Text } from "@/components/ui/Text";
import { mcpServerRouteParam } from "@/lib/sources";
import { isOrganizationWideKind } from "@/pages/agents/agent-policy-grants";
import type { ChallengeBucket } from "@gram/client/models/components/challengebucket.js";
import {
  Blocks,
  Bot,
  Building2,
  ChevronRight,
  FolderOpen,
  Plug,
  Terminal,
} from "lucide-react";
import { Link } from "react-router";
import type { ResourceLinkMaps } from "./useResourceLinkMaps";

// Fallback for resource ids we cannot resolve to a display name (deleted
// rows, kinds with no org-level lookup): a truncated mono chip with the full
// id on hover, instead of a raw UUID in running text.
function IdChip({ id }: { id: string }): JSX.Element {
  return (
    <code
      className="bg-muted text-muted-foreground shrink-0 px-1.5 py-0.5 font-mono text-xs"
      title={id}
    >
      {id.length > 12 ? `${id.slice(0, 8)}…` : id}
    </code>
  );
}

export function ResourceLink({
  challenge,
  orgSlug,
  projectMap,
  toolsetMap,
  mcpServerMap,
}: {
  /** A challenge bucket, or anything naming a resource the same way. */
  challenge: Pick<ChallengeBucket, "resourceKind" | "resourceId" | "projectId">;
  orgSlug: string;
} & ResourceLinkMaps): JSX.Element {
  const { resourceKind, resourceId, projectId } = challenge;

  if (!resourceKind || !resourceId) {
    return (
      <Text variant="body" className="text-muted-foreground text-sm">
        —
      </Text>
    );
  }

  let to: string | null = null;
  let label = resourceId;
  let IconEl: typeof Building2 | null = null;

  if (isOrganizationWideKind(resourceKind)) {
    label = "Organization";
    IconEl = Building2;
    to = `/${orgSlug}`;
  } else if (resourceKind === "project") {
    const proj = projectMap.get(resourceId);
    label = proj?.name ?? resourceId;
    IconEl = FolderOpen;
    to = proj ? `/${orgSlug}/projects/${proj.slug}` : null;
  } else if (resourceKind === "assistant") {
    IconEl = Bot;
    // Assistant checks carry the assistant id (or the project id for
    // project-level operations such as create), always with the project id on
    // the bucket, so link to the project's assistants list.
    const proj =
      projectMap.get(resourceId) ??
      (projectId ? projectMap.get(projectId) : undefined);
    if (proj) {
      label = proj.name;
      to = `/${orgSlug}/projects/${proj.slug}/assistants`;
    }
  } else if (resourceKind === "mcp") {
    IconEl = Plug;
    // Grants use resource_kind "mcp" for both server flavors: the resource id
    // is the toolset id for toolset-backed servers and the mcp_servers row id
    // for remote/tunneled ones, so try both maps.
    const toolset = toolsetMap.get(resourceId);
    const mcpServer = toolset ? undefined : mcpServerMap.get(resourceId);
    if (toolset) {
      label = toolset.name;
      const proj = projectMap.get(toolset.projectId);
      // The server's own page when its server is known. /toolsets/<slug>
      // only redirects there, and is kept for a toolset no server serves.
      const page = toolset.server
        ? `mcp/${mcpServerRouteParam(toolset.server)}`
        : `toolsets/${toolset.slug}`;
      to = proj ? `/${orgSlug}/projects/${proj.slug}/${page}` : null;
    } else if (mcpServer) {
      label = mcpServer.name ?? mcpServer.slug ?? resourceId;
      const proj = projectMap.get(mcpServer.projectId);
      // The route accepts the row id or slug, so a slugless row still links.
      to = proj
        ? `/${orgSlug}/projects/${proj.slug}/mcp/${mcpServerRouteParam({ id: resourceId, slug: mcpServer.slug })}`
        : null;
    } else {
      label = resourceId;
    }
  } else if (resourceKind === "skill") {
    IconEl = Terminal;
    // Skill scopes are project-scoped: the resource id is the project id, so a
    // direct project lookup is enough (same as the "project" branch above).
    const proj = projectMap.get(resourceId);
    if (proj) {
      label = proj.name;
      to = `/${orgSlug}/projects/${proj.slug}/skills`;
    }
  } else if (resourceKind === "environment") {
    IconEl = Blocks;
    // Environment checks carry either the project id or a specific environment
    // id as the resource id, always with the project id on the bucket. There is
    // no org-wide environment lookup to resolve an environment id to a slug, so
    // link to the project's environments list.
    const proj =
      projectMap.get(resourceId) ??
      (projectId ? projectMap.get(projectId) : undefined);
    if (proj) {
      label = proj.name;
      to = `/${orgSlug}/projects/${proj.slug}/environments`;
    }
  }

  if (to) {
    return (
      <Link
        to={to}
        className="text-primary hover:text-primary/80 inline-flex items-center gap-1.5 truncate text-sm underline underline-offset-4"
      >
        {IconEl && <IconEl className="h-3.5 w-3.5 shrink-0 opacity-60" />}
        <span className="truncate">{label}</span>
        <ChevronRight className="h-3 w-3 shrink-0" />
      </Link>
    );
  }

  return (
    <span className="text-muted-foreground inline-flex items-center gap-1.5 truncate text-sm">
      {IconEl && <IconEl className="h-3.5 w-3.5 shrink-0" />}
      {label === resourceId ? (
        <IdChip id={resourceId} />
      ) : (
        <span className="truncate">{label}</span>
      )}
    </span>
  );
}

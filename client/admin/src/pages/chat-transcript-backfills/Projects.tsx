import type { JSX } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCwIcon, ShieldIcon } from "lucide-react";
import { toast } from "sonner";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { chatTranscriptProjectsQuery } from "@/lib/adminQueries";
import {
  errorMessage,
  setChatTranscriptMode,
  type ChatTranscriptMode,
  type ChatTranscriptOrganization,
  type ChatTranscriptProject,
} from "@/lib/gramAdminApi";

import { count, modeChangeSummary } from "./backfillModel";
import { Completion } from "./Completion";

const modeVariant: Record<
  ChatTranscriptMode,
  "default" | "secondary" | "outline"
> = {
  plaintext: "outline",
  shadow: "secondary",
  encrypted: "default",
};

const explainShadow =
  "Every new message also gets an encrypted transcript, beside its plaintext. A project cannot go back to plaintext mode.";

// The projects of one organization, with the controls that move them from
// plaintext to shadow mode.
export function Projects({
  organization,
}: {
  organization: ChatTranscriptOrganization;
}): JSX.Element {
  const client = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const query = chatTranscriptProjectsQuery(organization.id);
  const { data, error, isFetching, refetch } = useQuery(query);
  const projects = data ?? [];

  const change = useMutation({
    mutationFn: setChatTranscriptMode,
    onSuccess: (changes) => {
      const { changed, blocked, blockedCount } = modeChangeSummary(
        changes,
        projects,
      );
      if (changed) toast.success(changed);
      if (blockedCount > 0)
        toast.error(
          `${count(blockedCount, "project is", "projects are")} not ready`,
          { description: blocked.join(" ") },
        );
    },
    onError: (e) => toast.error(errorMessage(e)),
    onSettled: () => client.invalidateQueries({ queryKey: query.queryKey }),
  });

  const ask = (targets: ChatTranscriptProject[]) => {
    void (async () => {
      const [only] = targets;
      const target =
        only && targets.length === 1
          ? `${only.name} (${only.slug})`
          : count(targets.length, "project", "projects");
      const ok = await confirm({
        title: `Turn on shadow mode for ${target}?`,
        description:
          targets.length > 1
            ? `${explainShadow} Projects: ${targets.map((p) => p.slug).join(", ")}.`
            : explainShadow,
        confirmLabel: "Turn on shadow mode",
      });
      if (!ok) return;
      change.mutate({
        organizationId: organization.id,
        projectIds: targets.map((p) => p.id),
        mode: "shadow",
      });
    })();
  };

  if (error && !data)
    return (
      <div className="flex items-center gap-2 py-2">
        <p className="text-sm text-destructive">{errorMessage(error)}</p>
        <Button
          size="sm"
          variant="outline"
          disabled={isFetching}
          onClick={() => void refetch()}
        >
          <RefreshCwIcon className={isFetching ? "animate-spin" : ""} />
          Retry
        </Button>
      </div>
    );
  if (!data)
    return <p className="text-sm text-muted-foreground">Counting messages…</p>;
  if (projects.length === 0)
    return <p className="text-sm text-muted-foreground">No projects</p>;

  const plaintext = projects.filter((p) => p.transcript_mode === "plaintext");

  return (
    <div
      className="flex flex-col gap-3 py-2"
      data-testid={`projects-${organization.slug}`}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 text-sm text-muted-foreground">
          {count(projects.length, "project", "projects")}
          {error && (
            <span className="text-destructive">
              (refresh failed: {errorMessage(error)})
            </span>
          )}
          <Button
            size="sm"
            variant="ghost"
            disabled={isFetching}
            onClick={() => void refetch()}
            aria-label={`Count the projects of ${organization.name} again`}
          >
            <RefreshCwIcon className={isFetching ? "animate-spin" : ""} />
          </Button>
        </div>
        <Button
          size="sm"
          variant="outline"
          disabled={plaintext.length === 0 || change.isPending}
          onClick={() => ask(plaintext)}
        >
          <ShieldIcon />
          Shadow all ({plaintext.length})
        </Button>
      </div>
      <ul className="flex flex-col divide-y rounded-md border">
        {projects.map((project) => (
          <li
            key={project.id}
            className="grid grid-cols-[minmax(0,1fr)_6rem_minmax(0,2fr)_11rem] items-center gap-4 px-3 py-2"
            data-testid={`project-${project.slug}`}
          >
            <span className="truncate">
              <span className="font-medium">{project.name}</span>{" "}
              <span className="text-xs text-muted-foreground">
                {project.slug}
              </span>
            </span>
            <span>
              <Badge variant={modeVariant[project.transcript_mode]}>
                {project.transcript_mode}
              </Badge>
            </span>
            <Completion
              name={project.name}
              sealed={project.sealed_messages}
              total={project.total_messages}
            />
            <span className="flex justify-end">
              <NextStep
                project={project}
                disabled={change.isPending}
                onChange={() => ask([project])}
              />
            </span>
          </li>
        ))}
      </ul>
      {confirmDialog}
    </div>
  );
}

function NextStep({
  project,
  disabled,
  onChange,
}: {
  project: ChatTranscriptProject;
  disabled: boolean;
  onChange: () => void;
}) {
  if (project.transcript_mode !== "plaintext") return null;
  return (
    <Button
      size="sm"
      variant="outline"
      disabled={disabled}
      onClick={onChange}
      aria-label={`Turn on shadow mode for ${project.name}`}
    >
      <ShieldIcon />
      Turn on shadow
    </Button>
  );
}

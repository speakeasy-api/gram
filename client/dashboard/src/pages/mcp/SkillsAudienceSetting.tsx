import { Switch } from "@/components/ui/Switch";
import { Text } from "@/components/ui/Text";
import { useRBAC } from "@/hooks/useRBAC";
import { handleError } from "@/lib/errors";
import { invalidateMcpServerQueries } from "@/lib/mcp-server-visibility";
import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import { useSetMcpServerSkillsAudienceMutation } from "@gram/client/react-query/setMcpServerSkillsAudience.js";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";

export type SkillsAudienceServer = Pick<
  McpServer,
  "id" | "projectId" | "toolsetId" | "visibility" | "skillsAudience"
>;

/**
 * Lets a public server serve its linked skills to everyone it admits, such
 * as end users who sign in through the organization's own OAuth provider,
 * not only members of the organization. Off by default: once on, the
 * server's linked skills are as public as the server.
 */
export function SkillsAudienceSetting({
  mcpServer,
}: {
  mcpServer: SkillsAudienceServer;
}): JSX.Element {
  const queryClient = useQueryClient();
  const { hasScope } = useRBAC();
  const canWrite = hasScope(
    "mcp:write",
    // A hosted server is granted under its toolset id, like the API checks it.
    mcpServer.toolsetId ?? mcpServer.id,
    mcpServer.projectId,
  );
  const isPublic = mcpServer.visibility === "public";
  const servesAllUsers = mcpServer.skillsAudience === "all_users";

  const mutation = useSetMcpServerSkillsAudienceMutation({
    onSuccess: async (_, variables) => {
      await invalidateMcpServerQueries(queryClient);
      toast.success(
        variables.request.setSkillsAudienceRequestBody.skillsAudience ===
          "all_users"
          ? "Skills are served to everyone who connects"
          : "Skills are served to members only",
      );
    },
    onError: (error) => {
      handleError(error, { title: "Couldn't change who gets these skills" });
    },
  });

  const set = (allUsers: boolean) =>
    mutation.mutate({
      request: {
        setSkillsAudienceRequestBody: {
          id: mcpServer.id,
          skillsAudience: allUsers ? "all_users" : "members",
        },
      },
    });

  // Turning it off is always allowed, so a server made private can still
  // drop a stored choice that no longer applies.
  const disabled =
    !canWrite || mutation.isPending || (!isPublic && !servesAllUsers);

  return (
    <div className="border-border mb-4 flex items-start justify-between gap-4 border p-4">
      <div className="min-w-0">
        <Text id="skills-audience-label" className="block font-medium">
          Serve to everyone who connects
        </Text>
        <Text small muted className="mt-1 block">
          {isPublic
            ? "By default only members of your organization get these skills. Turn this on to also serve them to anyone this server lets in, such as people who sign in with your own OAuth provider. Anything you link here becomes as public as the server."
            : "Only a public server can serve skills beyond your organization. Members of your organization get these skills."}
        </Text>
        {servesAllUsers && !isPublic ? (
          <Text small className="text-warning mt-2 block">
            This server isn't public, so only members get these skills.
          </Text>
        ) : null}
      </div>
      <Switch
        checked={servesAllUsers}
        onCheckedChange={set}
        disabled={disabled}
        aria-labelledby="skills-audience-label"
      />
    </div>
  );
}

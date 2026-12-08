import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { queryKeyOrganizationUserSessionIssuer } from "@gram/client/react-query/organizationUserSessionIssuer.js";
import { queryKeyUserSessionIssuer } from "@gram/client/react-query/userSessionIssuer.js";
import { useUpdateOrganizationUserSessionIssuerMutation } from "@gram/client/react-query/updateOrganizationUserSessionIssuer.js";
import { useUpdateUserSessionIssuerMutation } from "@gram/client/react-query/updateUserSessionIssuer.js";
import {
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useRef } from "react";
import { toast } from "sonner";
import { invalidateIssuers } from "./invalidateIssuers";
import { sortedHosts } from "./redirectHosts";

/**
 * How a provider's settings can be changed from the page showing them: an
 * organization-wide one through the organization, a project's own from that
 * project, and any other project's not at all.
 */
export type EditPath =
  | { kind: "organization" }
  | { kind: "project" }
  | { kind: "elsewhere"; projectName: string };

export function editPathFor(
  issuer: UserSessionIssuer,
  editableProjectId: string | undefined,
): EditPath {
  if (issuer.projectId === "") return { kind: "organization" };
  if (issuer.projectId === editableProjectId) return { kind: "project" };
  return {
    kind: "elsewhere",
    projectName: issuer.projectName ?? "its project",
  };
}

export const SAVE_SCOPE: Record<"organization" | "project", Scope> = {
  organization: "org:admin",
  project: "project:write",
};

/** The line under a settings panel: who it applies to, or where to change it. */
export function settingsFooterHint(path: EditPath): string {
  if (path.kind === "elsewhere") {
    return `Change this on the MCP Sign-in page of the ${path.projectName} project.`;
  }
  if (path.kind === "organization") {
    return "Applies to every MCP server that uses it, in every project.";
  }
  return "Applies to every MCP server that uses it.";
}

export type ProviderSettingsChanges = {
  allowedRedirectHosts?: string[];
  sessionDurationHours?: number;
  /** Seconds; 0 removes the timeout. */
  sessionInactivityTimeoutSeconds?: number;
  clientIdMetadataAdmissionMode?: "presets" | "open";
  dynamicClientRegistrationAdmissionMode?: "enabled" | "disabled";
};

export const redirectPolicyVerificationKey = (id: string) =>
  ["redirect-policy-verification", id] as const;

export type RedirectPolicyVerification = {
  saved: UserSessionIssuer;
  readRevisions: WeakMap<object, number>;
};

export function redirectPolicyVerified(
  client: QueryClient,
  verification: RedirectPolicyVerification,
  displayed: UserSessionIssuer,
): boolean {
  if (
    displayed.updatedAt > verification.saved.updatedAt ||
    sortedHosts(displayed.allowedRedirectHosts).join("\n") ===
      sortedHosts(verification.saved.allowedRedirectHosts).join("\n")
  ) {
    return true;
  }
  // Even within the same wire timestamp, a successful read started after
  // the save can establish the current policy without trusting a stale cache.
  return client
    .getQueryCache()
    .findAll({
      queryKey: queryKeyOrganizationUserSessionIssuer({ id: displayed.id }),
    })
    .some(
      (query) =>
        query.state.data === displayed &&
        query.state.status === "success" &&
        query.state.dataUpdateCount >
          (verification.readRevisions.get(query) ?? 0),
    );
}

/**
 * Saves a provider's settings through whichever path can change them, so each
 * section saves on its own.
 */
export function useSaveProviderSettings(
  issuer: UserSessionIssuer,
  path: EditPath,
  onSaved?: () => void,
): {
  save: (changes: ProviderSettingsChanges) => void;
  isPending: boolean;
  error: Error | null;
} {
  const queryClient = useQueryClient();
  const submitted = useRef<{
    fields: (keyof ProviderSettingsChanges)[];
    revisions: Map<QueryKey, number | undefined>;
  }>(undefined);
  const issuerDetailEntries = () => [
    ...queryClient.getQueriesData<UserSessionIssuer>({
      queryKey: queryKeyOrganizationUserSessionIssuer({ id: issuer.id }),
    }),
    ...queryClient.getQueriesData<UserSessionIssuer>({
      queryKey: queryKeyUserSessionIssuer({}).slice(0, 3),
    }),
  ];
  const onSuccess = async (result: UserSessionIssuer): Promise<void> => {
    // Keep a successful save visible after a failed refetch: copy the saved
    // fields into each cached read. A tied wire timestamp is safe to patch
    // only if that cache entry has not changed.
    const { fields, revisions } = submitted.current ?? {
      fields: [],
      revisions: new Map<QueryKey, number | undefined>(),
    };
    if (fields.length > 0) {
      for (const [key, current] of issuerDetailEntries()) {
        if (
          current?.id === result.id &&
          (current.updatedAt < result.updatedAt ||
            (current.updatedAt.valueOf() === result.updatedAt.valueOf() &&
              revisions.has(key) &&
              revisions.get(key) ===
                queryClient.getQueryState(key)?.dataUpdateCount))
        ) {
          const patched: UserSessionIssuer = {
            ...current,
            updatedAt: result.updatedAt,
          };
          for (const field of fields) {
            Object.assign(patched, { [field]: result[field] });
          }
          queryClient.setQueryData(key, patched);
        }
      }
    }
    if (fields.includes("allowedRedirectHosts")) {
      const reads = queryClient.getQueryCache().findAll({
        queryKey: queryKeyOrganizationUserSessionIssuer({ id: result.id }),
      });
      queryClient.setQueryData<RedirectPolicyVerification>(
        redirectPolicyVerificationKey(result.id),
        {
          saved: result,
          // An evicted query gets a new identity and a fresh counter.
          readRevisions: new WeakMap(
            reads.map((query) => [query, query.state.dataUpdateCount]),
          ),
        },
      );
    }
    await invalidateIssuers(queryClient);
    onSaved?.();
    toast.success("Saved");
  };
  // Never resume an old settings write from the offline mutation queue.
  const mutationOptions = {
    onSuccess,
    networkMode: "always",
    retry: false,
  } as const;
  const organizationUpdate =
    useUpdateOrganizationUserSessionIssuerMutation(mutationOptions);
  const projectUpdate = useUpdateUserSessionIssuerMutation(mutationOptions);
  const update =
    path.kind === "organization" ? organizationUpdate : projectUpdate;

  return {
    save: (changes) => {
      submitted.current = {
        fields: Object.keys(changes) as (keyof ProviderSettingsChanges)[],
        revisions: new Map(
          issuerDetailEntries()
            .filter(([, current]) => current?.id === issuer.id)
            .map(([key]) => [
              key,
              queryClient.getQueryState(key)?.dataUpdateCount,
            ]),
        ),
      };
      const form = { id: issuer.id, ...changes };
      if (path.kind === "organization") {
        organizationUpdate.mutate({
          request: { updateOrganizationUserSessionIssuerForm: form },
        });
      } else if (path.kind === "project") {
        projectUpdate.mutate({
          request: { updateUserSessionIssuerForm: form },
        });
      }
    },
    isPending: update.isPending,
    error: update.error,
  };
}

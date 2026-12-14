import { z } from "zod";

import { gramAdminFetch } from "@/lib/gramAdminApi";

const whoFixes = z.enum([
  "person",
  "admin",
  "provider",
  "app",
  "speakeasy",
  "unknown",
]);

const problemSchema = z.object({
  key: z.string(),
  organization_id: z.string(),
  organization_name: z.string(),
  organization_slug: z.string(),
  project_id: z.string(),
  project_name: z.string(),
  project_slug: z.string(),
  opens_in_overview: z.boolean(),
  server: z.object({ id: z.string(), name: z.string() }).optional(),
  sign_in_provider: z.object({ id: z.string(), slug: z.string() }).optional(),
  headline: z.string(),
  who_fixes: whoFixes,
  people_count: z.number(),
  since: z.string(),
  since_at_least: z.boolean(),
  last_failed_at: z.string(),
});

const listSchema = z.object({
  as_of: z.string(),
  problems: z.array(problemSchema),
  problems_not_shown: z.number(),
  projects_read: z.number(),
  projects_not_read: z.number(),
  cut_short: z.boolean(),
});

export type ConnectionProblem = z.infer<typeof problemSchema>;
export type ConnectionProblems = z.infer<typeof listSchema>;
export type WhoFixes = z.infer<typeof whoFixes>;

export const WHO_FIXES_LABELS: Record<WhoFixes, string> = {
  person: "The person",
  admin: "Organization admin",
  provider: "Service provider",
  app: "App maker",
  speakeasy: "Speakeasy",
  unknown: "Unknown",
};

export function enterpriseConnectionProblemsQuery(): {
  queryKey: string[];
  queryFn: (context: { signal: AbortSignal }) => Promise<ConnectionProblems>;
  staleTime: number;
  refetchOnMount: "always";
  refetchOnWindowFocus: boolean;
} {
  return {
    queryKey: ["admin", "enterprise-connection-problems"],
    queryFn: async ({ signal }): Promise<ConnectionProblems> =>
      listSchema.parse(
        await gramAdminFetch<unknown>(
          "/admin/connectionProblems.listEnterprise",
          { cache: "no-store", signal },
        ),
      ),
    // Each read scans every enterprise project: read on opening the page and when asked, not on focus.
    staleTime: 60_000,
    refetchOnMount: "always",
    refetchOnWindowFocus: false,
  };
}

// The key every one-person problem shares: their own key is derived from the person.
export const ONE_PERSON_KEY = "one_person";

// The project's Overview in the organization's dashboard, opened on the problem
// only when the Overview can place it; otherwise the Overview alone. A
// one-person problem never sends its key, so nothing derived from the person
// rides in the link.
export function dashboardProblemTarget(problem: ConnectionProblem): {
  projectId: string;
  connectionProblemKey?: string;
} {
  return problem.opens_in_overview && problem.key !== ONE_PERSON_KEY
    ? { projectId: problem.project_id, connectionProblemKey: problem.key }
    : { projectId: problem.project_id };
}

// What the empty list means: nothing found, nothing found in part of the projects, or nothing checked.
export function emptyListMessage(list: ConnectionProblems): string {
  if (list.projects_read === 0 && list.projects_not_read > 0) {
    return "No project could be checked. Try again in a minute.";
  }
  return list.cut_short
    ? "No suspected connection problem was found in the projects that were checked."
    : "No enterprise organization has a suspected connection problem right now.";
}

// Why the list may be missing problems, in plain words, or nothing when it is complete.
export function cutShortNote(list: ConnectionProblems): string | undefined {
  if (!list.cut_short) return undefined;
  const reasons: string[] = [];
  if (list.projects_not_read > 0) {
    reasons.push(
      list.projects_not_read === 1
        ? "1 project could not be checked."
        : `${list.projects_not_read} projects could not be checked.`,
    );
  }
  if (list.problems_not_shown > 0) {
    reasons.push(
      list.problems_not_shown === 1
        ? "1 more problem is not shown."
        : `${list.problems_not_shown} more problems are not shown.`,
    );
  }
  if (reasons.length === 0) {
    reasons.push("Too many projects had failures to check them all.");
  }
  return ["This list may be incomplete.", ...reasons].join(" ");
}

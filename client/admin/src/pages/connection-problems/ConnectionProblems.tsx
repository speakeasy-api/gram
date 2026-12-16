import type { JSX } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { badgeTone } from "@/lib/badgeTone";
import { errorMessage, organizationDashboardUrl } from "@/lib/gramAdminApi";
import { LEAVES_THE_APP } from "@/lib/impersonation";
import { serverLogsUrl } from "@/pages/organization/mcpServerHealthModel";

import {
  cutShortNote,
  dashboardProblemTarget,
  emptyListMessage,
  enterpriseConnectionProblemsQuery,
  WHO_FIXES_LABELS,
  type ConnectionProblem,
} from "./connectionProblemsApi";

const linkClass = "underline-offset-4 hover:underline";

function at(value: string): string {
  return new Date(value).toLocaleString("en-GB", {
    dateStyle: "medium",
    timeStyle: "short",
  });
}

// A few minutes before the start, so the first failures are in view.
const LOGS_LEAD_MS = 5 * 60_000;

// Where to go from the problem: its panel in the organization's dashboard, and,
// when they apply, the server's logs or its global sign-in provider.
function ProblemLinks({
  problem,
  asOf,
}: {
  problem: ConnectionProblem;
  asOf: string;
}): JSX.Element {
  const target = dashboardProblemTarget(problem);
  return (
    <div className="flex flex-col items-start gap-1">
      {
        // POST so the admin origin check protects handoff issuance, `_blank`
        // so this list stays open, and noopener without noreferrer, which
        // would send Origin: null and fail the admin CSRF check.
        <form
          method="post"
          action={organizationDashboardUrl(problem.organization_id, target)}
          target="_blank"
          rel="noopener"
        >
          <Button type="submit" variant="link" size="xs" className="h-auto p-0">
            {target.connectionProblemKey
              ? "Open problem in dashboard"
              : "Open project overview"}
            <span className="sr-only">{LEAVES_THE_APP}</span>
          </Button>
        </form>
      }
      {problem.who_fixes === "speakeasy" && problem.server && (
        <a
          href={serverLogsUrl(problem.server.id, {
            from: new Date(new Date(problem.since).getTime() - LOGS_LEAD_MS),
            to: new Date(asOf),
          })}
          target="_blank"
          rel="noopener noreferrer"
          className={`${linkClass} text-sm`}
        >
          Server logs
          <span className="sr-only"> (opens Datadog)</span>
        </a>
      )}
      {problem.sign_in_provider && (
        <Link
          to="/remote-session-issuers/$issuerId"
          params={{ issuerId: problem.sign_in_provider.id }}
          className={`${linkClass} text-sm`}
        >
          Sign-in provider
        </Link>
      )}
    </div>
  );
}

function ProblemRow({
  problem,
  asOf,
}: {
  problem: ConnectionProblem;
  asOf: string;
}): JSX.Element {
  return (
    <TableRow>
      <TableCell>
        <Link
          to="/organizations/$idOrSlug"
          params={{ idOrSlug: problem.organization_id }}
          className={linkClass}
        >
          {problem.organization_name}
        </Link>
      </TableCell>
      <TableCell>
        <Link
          to="/organizations/$idOrSlug/projects/$projectIdOrSlug"
          params={{
            idOrSlug: problem.organization_id,
            projectIdOrSlug: problem.project_id,
          }}
          className={linkClass}
        >
          {problem.project_name}
        </Link>
      </TableCell>
      <TableCell>
        {problem.server ? (
          <Link
            to="/organizations/$idOrSlug/mcp-servers/$serverId"
            params={{
              idOrSlug: problem.organization_id,
              serverId: problem.server.id,
            }}
            search={{ project: problem.project_id }}
            className={linkClass}
          >
            {problem.server.name}
          </Link>
        ) : (
          "–"
        )}
      </TableCell>
      <TableCell className="max-w-md min-w-64 whitespace-normal">
        {problem.headline}
      </TableCell>
      <TableCell>
        <Badge
          variant="outline"
          className={
            problem.who_fixes === "speakeasy"
              ? badgeTone.warning
              : badgeTone.neutral
          }
        >
          {WHO_FIXES_LABELS[problem.who_fixes]}
        </Badge>
      </TableCell>
      <TableCell className="text-right tabular-nums">
        {problem.people_count}
      </TableCell>
      <TableCell className="whitespace-nowrap">
        {problem.since_at_least
          ? `at least ${at(problem.since)}`
          : at(problem.since)}
      </TableCell>
      <TableCell>
        <ProblemLinks problem={problem} asOf={asOf} />
      </TableCell>
    </TableRow>
  );
}

export function ConnectionProblems(): JSX.Element {
  const list = useQuery(enterpriseConnectionProblemsQuery());
  const data = list.data;
  const note = data ? cutShortNote(data) : undefined;

  return (
    <div className="space-y-6 md:p-6">
      <div className="flex flex-col items-start gap-4 sm:flex-row sm:justify-between">
        <div>
          <h1 className="text-2xl font-semibold">Connection problems</h1>
          <p className="text-muted-foreground">
            Suspected MCP connection problems in enterprise organizations right
            now, newest first. The list is read when you open this page.
          </p>
        </div>
        {(data || list.isError) && (
          <Button
            variant="outline"
            disabled={list.isFetching}
            onClick={() => void list.refetch()}
          >
            {list.isFetching ? "Reading…" : list.isError ? "Retry" : "Refresh"}
          </Button>
        )}
      </div>
      {list.isPending && (
        <p role="status">
          Reading connection problems. This can take up to 30 seconds.
        </p>
      )}
      {list.isError && <p role="alert">{errorMessage(list.error)}</p>}
      {data && (
        <p className="text-sm text-muted-foreground">
          Read at {at(data.as_of)}.
        </p>
      )}
      {note && (
        <p role="status" className="rounded-md border px-4 py-3 text-sm">
          {note}
        </p>
      )}
      {data && data.problems.length === 0 && (
        <p className="text-muted-foreground">{emptyListMessage(data)}</p>
      )}
      {data && data.problems.length > 0 && (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Organization</TableHead>
              <TableHead>Project</TableHead>
              <TableHead>MCP server</TableHead>
              <TableHead>What is wrong</TableHead>
              <TableHead>Who fixes it</TableHead>
              <TableHead className="text-right">People</TableHead>
              <TableHead>Since</TableHead>
              <TableHead>Go to</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {data.problems.map((problem, i) => (
              // One-person problems share a key, so the position keeps rows apart.
              <ProblemRow
                key={`${problem.project_id}:${problem.key}:${i}`}
                problem={problem}
                asOf={data.as_of}
              />
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

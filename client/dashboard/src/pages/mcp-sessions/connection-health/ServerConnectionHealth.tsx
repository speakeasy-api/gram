import { SegmentedControl } from "@/components/ui/SegmentedControl";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router";
import { connectionHealthNow, useSuspectedProblems } from "./api";
import { ConnectionLogsView } from "./ConnectionLogsView";
import { LOG_PARAMS, PROBLEM_PARAM, useSetSearchParam } from "./filters";
import { serviceDefinition, type ServerNoun } from "./format";
import { usePeopleHidden } from "./peopleHidden";
import { PeopleHiddenNotice } from "./PeopleHiddenNotice";
import { ProblemDetailSheet } from "./ProblemDetailSheet";
import { SuspectedProblems } from "./SuspectedProblems";

const VIEW_PARAM = "view";
const SHEET_PARAMS = [PROBLEM_PARAM];

/** A server's or gateway's suspected problems, then Active Sessions or its locked Connection Logs. */
export function ServerConnectionHealth({
  providerId,
  serverId,
  serverName,
  serverNoun = "server",
  sessions,
  sessionParams = [],
}: {
  providerId: string;
  serverId: string;
  serverName?: string;
  serverNoun?: ServerNoun;
  sessions: ReactNode;
  /** URL parameters the sessions view reads; those the logs also read are cleared on switching. */
  sessionParams?: readonly string[];
}): JSX.Element {
  const [searchParams, setSearchParams] = useSearchParams();
  const [now] = useState(connectionHealthNow);
  // A registration sheet lives in Active Sessions, so its link pins that view.
  const registrationLink =
    Boolean(searchParams.get("registration")) &&
    searchParams.get(VIEW_PARAM) !== "sessions";
  const view =
    registrationLink || searchParams.get(VIEW_PARAM) === "sessions"
      ? "sessions"
      : "logs";
  useEffect(() => {
    if (!registrationLink) return;
    setSearchParams(
      (prev) => {
        const params = new URLSearchParams(prev);
        params.set(VIEW_PARAM, "sessions");
        return params;
      },
      { replace: true },
    );
  }, [registrationLink, setSearchParams]);
  const scope = useMemo(
    () => ({ providerId, serverId }),
    [providerId, serverId],
  );
  const problems = useSuspectedProblems(scope);
  const shownProblems =
    problems.data?.viewerScope === "all" ? problems.data.problems : [];
  const peopleHidden = usePeopleHidden(problems.data);

  const setParam = useSetSearchParam(SHEET_PARAMS);
  const switchView = (next: string) => {
    if (next === view) return;
    setSearchParams(
      (prev) => {
        const params = new URLSearchParams(prev);
        for (const key of sessionParams)
          if (LOG_PARAMS.includes(key)) params.delete(key);
        if (next === "sessions") params.set(VIEW_PARAM, "sessions");
        else params.delete(VIEW_PARAM);
        return params;
      },
      { replace: true },
    );
  };

  return (
    <div className="space-y-8">
      {peopleHidden ? <PeopleHiddenNotice /> : null}
      <SuspectedProblems
        query={problems}
        now={now}
        onOpen={(problem) => setParam(PROBLEM_PARAM, problem.id)}
        serverNoun={serverNoun}
        viewedOn={{ id: serverId, name: serverName }}
        note={
          shownProblems.some((p) => p.part === "service") ? (
            <p className="text-muted-foreground text-sm">
              {serviceDefinition(serverNoun)}
            </p>
          ) : null
        }
      />
      <div className="space-y-4">
        <div className="flex">
          <SegmentedControl
            ariaLabel="Connections view"
            variant="view"
            value={view}
            onChange={switchView}
            options={[
              { value: "sessions", label: "Active Sessions" },
              { value: "logs", label: "Connection Logs" },
            ]}
          />
        </div>
        {view === "logs" ? (
          <ConnectionLogsView
            providerId={providerId}
            serverId={serverId}
            serverNoun={serverNoun}
            peopleNoticeAbove={peopleHidden}
          />
        ) : (
          sessions
        )}
      </div>
      <ProblemDetailSheet
        id={searchParams.get(PROBLEM_PARAM)}
        providerId={providerId}
        serverId={serverId}
        now={now}
        onClose={() => setParam(PROBLEM_PARAM, null)}
      />
    </div>
  );
}

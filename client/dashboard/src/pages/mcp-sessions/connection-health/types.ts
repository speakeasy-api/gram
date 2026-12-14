// mcpConnectionHealth API shapes (AIM-1029 contract, 2026-11-18), SDK camelCase.

export const ATTEMPT_OUTCOMES = [
  "connected",
  "failed",
  "blocked",
  "declined",
  "didnt_finish",
  "in_progress",
] as const;
export type Outcome = (typeof ATTEMPT_OUTCOMES)[number];

export const STEP_GROUPS = [
  "connect",
  "sign_in",
  "service_sign_in",
  "sign_in_renewal",
  "service_renewal",
  "listing_tools",
  "request",
  "other",
] as const;
export type StepGroup = (typeof STEP_GROUPS)[number];

/** The steps the design offers as filters. */
export const FILTER_STEPS: readonly StepGroup[] = STEP_GROUPS.filter(
  (step) => step !== "other",
);

/** Signing in to Speakeasy: the provider Overview counts attempts that ended at these steps. */
export const SIGN_IN_STEPS: readonly StepGroup[] = [
  "sign_in",
  "sign_in_renewal",
];

/** Signing in to Speakeasy, or connecting to the service behind a server. */
export type ProblemPart = "speakeasy" | "service";

/** Who has to fix a suspected problem, unknown when that is not known. */
export type WhoFixes =
  | "person"
  | "admin"
  | "provider"
  | "app"
  | "speakeasy"
  | "unknown";

/** The party that returned a failure. */
export type Source =
  | "service"
  | "server"
  | "app"
  | "identity_provider"
  | "speakeasy_setting"
  | "speakeasy";

export type ServerKind =
  | "mcp"
  | "gateway"
  | "toolset"
  | "authorization_server"
  | "none";

export type ViewerScope = "all" | "own";

export interface Person {
  subjectUrn: string;
  kind: "user" | "agent" | "apikey" | "workload" | "anonymous" | "other";
  userId?: string;
  name?: string;
  /** getAttempt only. */
  email?: string;
}

export interface App {
  /** "" when the app is not on the stored list. */
  family: string;
  /** "Unlisted app" when the family is unknown. */
  name: string;
  version?: string;
  appKey?: string;
}

export interface ServerRef {
  id: string;
  kind: ServerKind;
  name?: string;
}

interface Network {
  /** Opaque; the filter value. */
  key: string;
  /** First 4 hex characters, as shown. */
  label: string;
}

export interface AttemptFilters {
  outcomes?: Outcome[];
  steps?: StepGroup[];
  serverIds?: string[];
  memberIds?: string[];
  /** Subject URNs. */
  people?: string[];
  networks?: string[];
  /** App families; "" selects unlisted apps. */
  apps?: string[];
  /** "<family>@<version>". */
  appVersions?: string[];
  /** Reason codes. */
  reasons?: string[];
  /** Service hosts. */
  services?: string[];
}

export interface AttemptRangeRequest {
  userSessionIssuerId: string;
  serverId?: string;
  from: string;
  to: string;
  filters?: AttemptFilters;
}

export interface ListAttemptsRequest extends AttemptRangeRequest {
  cursor?: string;
  limit?: number;
}

/** One Connection Logs row; failed and blocked repeats fold into one (`count` > 1). */
export interface AttemptRow {
  /** Reference of the newest attempt in the row. */
  id: string;
  time: string;
  firstStartedAt: string;
  count: number;
  outcome: Outcome;
  step: StepGroup;
  reason?: string;
  /** What happened, for an administrator. */
  message?: string;
  /** The precise technical fact, when every cause of the reason shares one. */
  technicalMessage?: string;
  /** Absent on success, in progress, person-caused and multi-party reasons. */
  source?: Source;
  /** Absent: no known person. */
  person?: Person;
  network?: Network;
  app: App;
  server?: ServerRef;
  /** Gateway member on the ending step. */
  member?: ServerRef;
  service?: string;
}

export interface ListAttemptsResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  /** Support access: people are numbered, networks absent, people and network filters refused. */
  peopleHidden?: boolean;
  attempts?: AttemptRow[];
  nextCursor?: string;
}

export interface FacetValue {
  value: string;
  label?: string;
  attempts: number;
}

export interface AttemptFacets {
  outcomes: FacetValue[];
  steps: FacetValue[];
  servers: FacetValue[];
  members: FacetValue[];
  people: FacetValue[];
  networks: FacetValue[];
  apps: FacetValue[];
  appVersions: FacetValue[];
  reasons: FacetValue[];
  services: FacetValue[];
}

export interface AttemptCountsResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  peopleHidden?: boolean;
  totalAttempts?: number;
  facets?: AttemptFacets;
  truncated?: boolean;
}

export interface AttemptStep {
  at: string;
  step: StepGroup;
  storedStep: string;
  /** Raw step result, e.g. "signed_in", "failed". */
  result: string;
  final: boolean;
  reason?: string;
  message?: string;
  technicalMessage?: string;
  member?: ServerRef;
  service?: string;
}

export interface AttemptDetail extends AttemptRow {
  startedAt: string;
  userSessionIssuerId?: string;
  signInProvider?: { id: string; name: string };
  traceId?: string;
  steps: AttemptStep[];
  context: { grantType?: string; subReason?: string; retries: number };
}

export interface GetAttemptResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  peopleHidden?: boolean;
  found?: boolean;
  attempt?: AttemptDetail;
}

export type SummaryBucket = "hour" | "six_hours" | "day";

export interface SignInSummaryResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  peopleHidden?: boolean;
  bucket?: SummaryBucket;
  buckets?: {
    start: string;
    signIns: { succeeded: number; didNot: number };
    renewals: { succeeded: number; didNot: number };
  }[];
}

export interface SessionActivityResponse {
  days: { day: string; activeSessions: number }[];
  activeNow: number;
  averageSessionSeconds?: number;
  /** The average always covers the 30 days ending now. */
  averageWindowFrom: string;
  averageWindowTo: string;
  configuredSessionSeconds: number;
}

export interface DeniedClient {
  app: App;
  reason: string;
  message: string;
  technicalMessage?: string;
  attempts: number;
  people: number;
  networks: number;
  lastAt: string;
}

export interface DeniedClientsResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  peopleHidden?: boolean;
  clients?: DeniedClient[];
}

export type ProblemRule =
  | "same_server"
  | "same_service"
  | "same_app_version"
  | "one_person";

/** What a since time is: when the failing started, or the earliest failure recorded (it may have started earlier). */
export type SinceStart = "first_failure" | "earliest_seen";

export interface SuspectedProblem {
  id: string;
  /** "2 people can't connect to Linear". */
  headline: string;
  /** "Signing in to the service fails. Other apps worked there in this time." */
  fact: string;
  since: string;
  /** Older servers do not send it. */
  sinceStart?: SinceStart;
  lastFailedAt: string;
  peopleCount: number;
  /** Only when listed for one server. */
  peopleOnServerCount?: number;
  scope: {
    kind: "server" | "service" | "app_version" | "person";
    /** Server id, service host, family@version or subject URN. */
    id: string;
    name: string;
  };
  rule: ProblemRule;
  /** Whether the failures are the app connecting to Speakeasy or connecting to the service. */
  part: ProblemPart;
  /** Older servers do not send it. */
  whoFixes?: WhoFixes;
  /** Opens Connection Logs with exactly this item's rows. */
  filters: { from: string } & AttemptFilters;
}

export interface ListSuspectedProblemsResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  peopleHidden?: boolean;
  /** At most 100. Problems each person fixes themselves come last; most people first within each group. */
  problems: SuspectedProblem[];
  /** Problems before the cap. */
  problemsTotal: number;
}

/** A problem listed project-wide, with the one page that lists it when there is one. */
export type ProjectSuspectedProblem = SuspectedProblem & {
  /** Set when every failure hit this one MCP server directly. */
  server?: { id: string; name?: string; slug?: string };
  /** Set when every failure belongs to this one MCP sign-in. */
  userSessionIssuerId?: string;
};

export interface ListProjectSuspectedProblemsResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  peopleHidden?: boolean;
  problems: ProjectSuspectedProblem[];
  problemsTotal: number;
}

export interface SuspectedProblemDetail extends SuspectedProblem {
  source?: Source;
  /** At most the last 24 hours. */
  failedPer10Minutes: { start: string; attempts: number }[];
  lastConnectedAt?: string;
  /** People failing on the same scope who are not in this problem. */
  otherFailuresOnService: number;
  messages: {
    reason: string;
    message: string;
    adminMessage?: string;
    attempts: number;
  }[];
  /** One row per person, at most 50; `peopleTotal` counts them all. */
  people: {
    person: Person;
    /** At most 5; `appsTotal` counts them all. */
    apps: App[];
    appsTotal: number;
    /** At most 5; `serversTotal` counts them all. */
    servers: { server: ServerRef; member?: ServerRef }[];
    serversTotal: number;
    attempts: number;
    firstFailedAt: string;
    firstFailedStart?: SinceStart;
  }[];
  peopleTotal: number;
  /** At most 50, most attempts first. */
  servers: { server: ServerRef; member?: ServerRef; attempts: number }[];
  serversTotal: number;
  /** When the problem was read: the end of the chart, the messages and the links. */
  asOf: string;
  /** A filter list was too long to send, so unrelated failures may be counted. */
  countsWidened: boolean;
  /** People's own account connections to one server that worked recently and stopped: the fact leads. */
  stoppedConnections: boolean;
  /** Servers its failures reached, a gateway member counted as its server; missing when one reached none. */
  serverCount?: number;
  /** The one MCP server, when the viewer may open its page. */
  serverLink?: { id: string; name?: string; slug?: string };
}

export interface GetSuspectedProblemResponse {
  loggingEnabled: boolean;
  viewerScope: ViewerScope;
  peopleHidden?: boolean;
  found: boolean;
  problem?: SuspectedProblemDetail;
}

/** A killswitch in force, from the existing killswitches API. */
export interface ActiveKillswitch {
  id: string;
  userId: string;
  scope:
    | { type: "all_servers" }
    | { type: "selected_servers"; serverIds: string[] };
  /** Null when it holds until lifted. */
  until: string | null;
}

import type { AgentPolicyGrantForm } from "@gram/client/models/components/agentpolicygrantform.js";
import type { ReactNode } from "react";
import type { ComputedValueKey } from "./workloadCatalog";

/**
 * A platform's guided setup, written as components rather than carried as
 * data.
 *
 * The policy half — issuer, keys, subject shape, the values to collect — is
 * the server's, because the server validates tokens against it. How a setup
 * is explained is the dashboard's: it is prose and layout, it changes with
 * the UI around it, and routing it through a schema and an API only meant a
 * release on both sides to fix a sentence.
 */

/**
 * Where a step sits in the shape every federation setup has: say what you are
 * federating, save it, then point the platform at Speakeasy.
 *
 * The wizard reads this rather than a step's position: `create` is where its
 * Connect button goes, and `connect` steps describe work in another product's
 * console against a rule that has to exist first.
 */
type SetupPhase = "collect" | "create" | "connect";

/** What a step's body is given. */
export type SetupContext = {
  /** What the reader has typed so far, by field key. */
  values: Record<string, string>;
  setValue: (key: string, value: string) => void;
  /** The agent the rule will name. The wizard is making it, so it is told. */
  agentName: string;
  /**
   * The agent the setup is for, once it exists: the wizard makes it at the
   * create step, so a step before that has none. For a step that watches what
   * arrives as the agent.
   */
  agent: SetupAgent | null;
  /**
   * The access rule this wizard saved for the agent on this platform, or the
   * one it opened with. Null when it knows of none. Unlike `values`, typing
   * does not change it.
   */
  heldRule: { issuer: string; subject: string; matchKind: string } | null;
  /** Values only the server can supply: token endpoint, issuer URL, host. */
  computed: Partial<Record<ComputedValueKey, string>>;
  /** The servers the agent may call, with the URL a runtime calls each at. */
  servers: SetupServer[];
  /** The issuer picker, folded away unless it has something to explain. */
  issuerPicker: ReactNode;
  /** Set when the rule being saved already exists against another agent. */
  ruleConflict: string | null;
};

/** The agent a setup is for, and what the reader may see of it. */
export type SetupAgent = {
  id: string;
  /** The project the agent is bound to. Absent for one bound to none. */
  projectId?: string;
  /** The reader may edit the agent, which lets them list its conversations. */
  canEdit: boolean;
  /** The reader may manage the agent's sign-ins, which lets them list those. */
  canAuthorize: boolean;
};

/**
 * One MCP server the agent being set up may call. `resourceId` is the id its
 * grants and plugin entries name it by.
 */
export type SetupServer = {
  id: string;
  resourceId: string;
  name: string;
  mcpUrl: string;
  /**
   * The MCP authentication provider (inbound session issuer) the server signs
   * people in through. Only a token from that provider is accepted by it.
   */
  issuerId?: string;
  /** Where the server's settings live, to link to them. */
  projectSlug?: string;
  /** The project that owns the server, for project-scoped permissions. */
  projectId?: string;
  slug?: string;
};

export type SetupStep = {
  id: string;
  title: string;
  /** One or two words, for a stepper too full to carry the title. */
  short: string;
  phase: SetupPhase;
  body: (context: SetupContext) => ReactNode;
  /** Whether the reader has given this step what it asks for. */
  complete?: (context: SetupContext) => boolean;
};

/** What saving the setup writes: a trusted platform and one access rule. */
export type Connection = {
  name: string;
  description: string;
  issuer: string;
  jwksUri: string;
  subject: string;
  matchKind: "exact" | "wildcard";
};

export type PlatformSetup = {
  /** What the reader must already have, folded away on the first step. */
  requirements?: ReactNode;
  steps: SetupStep[];
  /** The rows to write, or null while the values are incomplete. */
  connection: (values: Record<string, string>) => Connection | null;
  /** Extra words Command K matches the platform's setup by. */
  keywords?: string[];
  /**
   * The platform's runtime gets its Speakeasy tokens its own way, such as the
   * device agent exchanging at each server, instead of from one shared MCP
   * authentication provider's token endpoint. Its servers then needn't share
   * a provider.
   */
  ownTokenExchange?: boolean;
  /**
   * Grants the agent needs beyond the servers it was given, for a platform
   * whose runtime calls more than MCP: the device agent polls for plugins and
   * sends hook events. Written onto the agent when it is created, and added to
   * an existing agent that lacks them, in the project the setup runs in.
   */
  agentGrants?: (
    organizationId: string,
    projectId: string,
  ) => AgentPolicyGrantForm[];
};

// The destinations the admin app offers from anywhere: the sidebar's global nav
// and the command palette's "Go to" group are the same views.
//
// It sits in `lib` beside `organizationFilters.ts`, and for the same reason:
// two surfaces read it, and a list declared inside either one of them would
// leave the other importing from a component.
//
// `as const` keeps each `to` a literal, which is what the router types check the
// link and the navigation against.

import {
  BuildingIcon,
  UsersIcon,
  CalculatorIcon,
  FolderIcon,
  BookOpenIcon,
  Grid2X2Icon,
  KeyRoundIcon,
  LockKeyholeIcon,
  ShieldCheckIcon,
  PlugZapIcon,
  ListChecksIcon,
  ChartColumnStackedIcon,
  ActivityIcon,
  GlobeIcon,
  GitForkIcon,
  MessageSquareIcon,
  FlaskConicalIcon,
  RocketIcon,
  BotIcon,
  PowerIcon,
  InboxIcon,
  UnplugIcon,
} from "lucide-react";

import { McpIcon } from "@/components/ui/mcp-icon";

export const ADMIN_NAV_GROUPS = [
  {
    label: "Account Management",
    items: [
      {
        to: "/organizations",
        label: "Organizations",
        // Only the palette reads these. They are the words an operator types for a
        // view whose name they do not have in front of them, so a term that misses
        // the label still finds the page rather than reading as "no results".
        keywords: "orgs accounts customers tenants companies",
        icon: BuildingIcon,
      },
      {
        to: "/users",
        label: "Users",
        keywords: "people email members directory",
        icon: UsersIcon,
      },
      {
        to: "/projects",
        label: "Projects",
        keywords: "project lookup workspace",
        icon: FolderIcon,
      },
      {
        to: "/api-keys",
        label: "Revoke API keys",
        keywords:
          "api keys revoke revocation credentials leaked compromised incident idle unused stale dry run",
        icon: KeyRoundIcon,
      },
      {
        to: "/stoken-calculator",
        label: "S-token Calculator",
        keywords: "stoken tokens pricing usage estimate",
        icon: CalculatorIcon,
      },
    ],
  },
  {
    label: "Platform Management",
    items: [
      {
        to: "/registry",
        label: "MCP Registry",
        keywords: "catalog mcp servers",
        icon: McpIcon,
      },
      {
        to: "/ai-clients/products",
        label: "AI clients",
        keywords:
          "ai client catalog products shadow ai cimd documents signatures vendors",
        icon: BotIcon,
        // Lit for every view in the section, the review queue included.
        activePrefix: "/ai-clients",
      },
      {
        to: "/integration-coverage",
        label: "Support matrix",
        keywords: "support matrix products capabilities integrations",
        icon: Grid2X2Icon,
      },
      {
        to: "/self-serve",
        label: "Self-serve signup",
        keywords: "self serve signup kill switch disable trial abuse",
        icon: PowerIcon,
      },
      {
        to: "/signup-offers",
        label: "Signup offers",
        keywords: "signup stripe promotion tailscale partner gateway",
        icon: BookOpenIcon,
      },
      {
        to: "/onboarding-steps",
        label: "Steps",
        keywords: "onboarding steps setup wizard cards groups playbooks",
        icon: ListChecksIcon,
      },
      {
        to: "/onboarding-playbooks",
        label: "Use Cases & Playbooks",
        keywords: "onboarding use cases playbooks outcomes default",
        icon: BookOpenIcon,
      },
      {
        to: "/hooks-rollout",
        label: "Hooks rollout",
        keywords: "hooks observability plugin version release pin posthog",
        icon: RocketIcon,
      },
      {
        to: "/remote-session-issuers",
        label: "Authorization Servers",
        keywords: "oauth identity providers issuers",
        icon: KeyRoundIcon,
      },
      {
        to: "/assistants",
        label: "Assistants",
        keywords: "assistant agent identity names migration kit runtime repair",
        icon: MessageSquareIcon,
      },
      {
        // Temporary, one-time tool.
        to: "/consolidation-station",
        label: "Consolidation Station",
        keywords:
          "mcp sign-in organization default consolidate merge user session issuers",
        icon: KeyRoundIcon,
      },
      {
        to: "/tailscale-oauth-migration",
        label: "Tailscale OAuth migration",
        keywords:
          "tailscale private network ingress oauth credentials organization encryption kms backfill finalize",
        icon: KeyRoundIcon,
      },
      {
        to: "/secret-backfills",
        label: "Secret backfills",
        keywords:
          "marketplace tokens plaintext hash function runner keys functions access organization encryption backfill",
        icon: LockKeyholeIcon,
      },
      {
        to: "/encryption-transitions",
        label: "Encryption transitions",
        keywords:
          "kms organization keys platform key dual write enroll rollback roll back finalize backfill",
        icon: LockKeyholeIcon,
      },
      {
        to: "/plugin-repository-migrations",
        label: "Plugin repository migrations",
        keywords:
          "github legacy plugins backfill immutable repository identity replacement",
        icon: GitForkIcon,
      },
      {
        to: "/platform-credentials",
        label: "Platform credentials",
        keywords:
          "external credentials gcp iam service account impersonation workload identity federation wif signing kms",
        icon: ShieldCheckIcon,
      },
      {
        to: "/custom-domains",
        label: "Custom domains",
        keywords: "dns cname routing target hostname domain vanity",
        icon: GlobeIcon,
      },
      {
        to: "/memory-evals",
        label: "Organizational Memory evals",
        keywords:
          "organizational memory team memory eval evals benchmark models summary digest accuracy compare",
        icon: FlaskConicalIcon,
      },
      {
        to: "/fleet-health",
        label: "Fleet health",
        keywords:
          "hook clients curl binary versions sessions inference device agents speakeasyd rollout",
        icon: ActivityIcon,
      },
      {
        to: "/connection-problems",
        label: "Connection problems",
        keywords:
          "mcp connection problems failing sign in enterprise customers health incidents",
        icon: UnplugIcon,
      },
      {
        to: "/platform-mcp-feedback",
        label: "Platform MCP feedback",
        keywords: "feedback reports ratings notes users platform mcp",
        icon: MessageSquareIcon,
      },
      {
        to: "/mcp-setup",
        label: "Admin MCP",
        keywords: "install connect agents claude codex cursor tailscale",
        icon: PlugZapIcon,
      },
      {
        to: "/customer-usage",
        label: "Customer usage",
        keywords: "spend billing usage customers paying growth estimate",
        icon: ChartColumnStackedIcon,
        // Rendered after the external Demo organization link rather than in
        // array order, so the sidebar lists it below that link.
        afterDemoOrganization: true,
      },
    ],
  },
] as const;

// Views the palette offers that have no sidebar entry of their own, because
// they are a tab of a page the sidebar does list.
const ADMIN_PALETTE_ONLY = [
  {
    to: "/ai-clients/review",
    label: "AI client review queue",
    keywords:
      "ai clients review queue candidates uncovered cimd dismiss customer specific",
    icon: InboxIcon,
  },
] as const;

export const ADMIN_NAV = [
  ...ADMIN_NAV_GROUPS.map((group) => group.items).flat(),
  ...ADMIN_PALETTE_ONLY,
];

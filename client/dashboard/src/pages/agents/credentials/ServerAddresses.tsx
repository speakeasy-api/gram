import { Button } from "@/components/ui/Button";
import { CopyButton } from "@/components/ui/CopyButton";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/Popover";
import { cn } from "@/lib/utils";
import { useRoutes } from "@/routes";
import { ChevronDown } from "lucide-react";
import { type JSX, useRef, useState } from "react";
import { Link } from "react-router";
import type { AgentServerAddresses } from "@gram/client/models/components/agentserveraddresses.js";
import type { AgentServerGatewayAddress } from "@gram/client/models/components/agentservergatewayaddress.js";
import type { InventoryServer } from "./useServerInventory";

type GatewayAddress = AgentServerGatewayAddress;

/** An address as a row shows it: the scheme says nothing a reader needs. */
function Address({
  url,
  copyLabel,
  wrap = false,
  beside = false,
}: {
  url: string;
  copyLabel: string;
  /** Written out in full, where there is room below for it to run on. */
  wrap?: boolean;
  /** After a name on the same line, which it drops under when stacked. */
  beside?: boolean;
}): JSX.Element {
  return (
    <>
      <span
        title={url}
        className={cn(
          "text-muted-foreground flex-1 font-mono text-xs break-all",
          // Wrapped where the addresses stack: cut short there, every
          // address on a deployment starts the same and reads the same.
          "min-w-0",
          !wrap && "sm:flex-initial sm:truncate",
          // Beside a gateway name it keeps a width while stacked, so it
          // drops under a long name instead of being squeezed next to it.
          beside && "min-w-48 sm:min-w-0",
        )}
      >
        {url.replace(/^https?:\/\//, "")}
      </span>
      <CopyButton
        text={url}
        size="xs"
        tooltip={copyLabel}
        className="shrink-0"
      />
    </>
  );
}

function GatewayLink({
  gateway,
  projectSlug,
  className,
}: {
  gateway: GatewayAddress;
  projectSlug: string;
  className?: string;
}): JSX.Element {
  // The gateway lives in the server's project, which need not be the page's.
  const routes = useRoutes({ projectSlug });
  return (
    <Link
      to={routes.mcp.gateway.overview.href(gateway.id)}
      title={gateway.name}
      className={cn(
        "min-w-0 truncate text-xs underline underline-offset-2",
        className,
      )}
    >
      {gateway.name}
    </Link>
  );
}

/**
 * Several gateways behind one control. Side by side they would run past the
 * end of the line, where the last of them could not be reached; listed here
 * each has its name, its whole address and its copy button.
 */
function GatewayList({
  gateways,
  projectSlug,
  label,
  trigger,
  namesOnly = false,
}: {
  gateways: GatewayAddress[];
  projectSlug: string;
  /** Names the list for a screen reader, which lands inside it. */
  label: string;
  /** What the control says; the count of gateways by default. */
  trigger?: string;
  /**
   * Each gateway by name alone, for gateways whose address the agent cannot
   * be sure to call: the name still links to its settings.
   */
  namesOnly?: boolean;
}): JSX.Element {
  const list = useRef<HTMLUListElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="tertiary"
          size="xs"
          // A sentence gives way on a narrow line, down to a width that still
          // shows it is a control; a count has nothing to give.
          className={cn("h-6 px-1.5", trigger ? "min-w-20 shrink" : "shrink-0")}
        >
          <span className="truncate">
            {trigger ?? `${gateways.length} gateways`}
          </span>
          <ChevronDown className="size-3 shrink-0" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        aria-label={label}
        // No taller than the room the screen leaves it: a long list scrolls
        // inside instead of running off the screen.
        className="max-h-[var(--radix-popover-content-available-height)] w-96 max-w-[90vw] overflow-y-auto"
        // Focus goes to the first gateway's name, so Tab runs through the
        // list. Left to the default it would go nowhere a keyboard can follow
        // from; put on a copy button it would open that button's tooltip.
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          list.current?.querySelector("a")?.focus();
        }}
        // One press closes the list from anywhere in it. Without this the
        // first press on a copy button only closes that button's tooltip.
        onKeyDown={(event) => {
          if (event.key === "Escape") setOpen(false);
        }}
      >
        <ul ref={list} className="space-y-3">
          {gateways.map((gateway) => (
            <li key={gateway.id} className="space-y-0.5">
              <GatewayLink
                gateway={gateway}
                projectSlug={projectSlug}
                className="block text-sm"
              />
              {!namesOnly && (
                <span className="flex items-start gap-1.5">
                  <Address
                    url={gateway.address.url}
                    copyLabel={`Copy ${gateway.name} gateway address`}
                    wrap
                  />
                </span>
              )}
            </li>
          ))}
        </ul>
      </PopoverContent>
    </Popover>
  );
}

/**
 * Gateways that serve the server but that the agent cannot be sure to call
 * through, named without an address: one by its name, several behind a
 * control that lists their names.
 */
function NamedGateways({
  gateways,
  projectSlug,
  one,
  several,
  label,
  title,
}: {
  gateways: GatewayAddress[];
  projectSlug: string;
  /** Said after the name of the only one. */
  one: string;
  /** Says what the several are, on the control that lists them. */
  several: string;
  label: string;
  /** The longer explanation, on hover. */
  title?: string;
}): JSX.Element {
  const only = gateways.length === 1 ? gateways[0] : undefined;
  return (
    <span
      title={title}
      className="border-border text-muted-foreground flex min-w-0 items-center gap-1 text-xs sm:border-l sm:pl-4"
    >
      {only ? (
        <>
          {/* Keeps enough of the name to tell the gateway by, beside the
              text that says why it has no address. */}
          <GatewayLink
            gateway={only}
            projectSlug={projectSlug}
            className="max-w-56 min-w-16"
          />
          <span className="shrink-0">{one}</span>
        </>
      ) : (
        <GatewayList
          gateways={gateways}
          projectSlug={projectSlug}
          label={label}
          trigger={several}
          namesOnly
        />
      )}
    </span>
  );
}

/**
 * Every address an agent can call one of its servers at, as the server
 * answered it: the server's own, then each gateway that serves the server and
 * admits the agent, then the gateways that serve it but turn the agent away,
 * named without an address. One line where they fit, so a row is the same size
 * before the answer as after, and a server no gateway serves shows only its
 * own address. A group that does not fit beside the others goes to the next
 * line rather than being squeezed until its gateway names or controls
 * disappear. A narrow screen has no room for one line, so there the gateways
 * go under the address.
 *
 * `addresses` is absent until the read answers, and stays absent for a server
 * the answer leaves out (one the reader may not see): the line then waits,
 * empty, and claims nothing.
 */
export function ServerAddresses({
  server,
  addresses,
}: {
  server: Pick<InventoryServer, "name" | "projectSlug">;
  addresses: AgentServerAddresses | undefined;
}): JSX.Element {
  const own = addresses?.address?.url;
  const serving = addresses?.gateways ?? [];
  // A gateway that turns the agent's credentials away serves the server to
  // people only: its address is not one the agent can call. Admission alone
  // does not make a route usable when the call still turns on the server's
  // own sign-in.
  const gateways = serving.filter(
    (gateway) => gateway.admitsMachineCallers && !gateway.dependsOnServerSignIn,
  );
  // An agent tied to no project is let in, or not, by the project of the
  // credential it uses, which the answer cannot know.
  const depends = serving.filter(
    (gateway) => gateway.admissionDependsOnCredential,
  );
  // A gateway that signs no caller in serves the server to anyone, but
  // whether a call reaches it turns on the server's own sign-in upstream,
  // which the answer cannot settle for every tool.
  const signIn = serving.filter(
    (gateway) =>
      gateway.dependsOnServerSignIn && !gateway.admissionDependsOnCredential,
  );
  const closed = serving.filter(
    (gateway) =>
      !gateway.admitsMachineCallers &&
      !gateway.admissionDependsOnCredential &&
      !gateway.dependsOnServerSignIn,
  );
  const only = gateways.length === 1 ? gateways[0] : undefined;
  return (
    <div className="flex min-w-0 flex-col gap-y-1 sm:min-h-6 sm:flex-row sm:flex-wrap sm:items-center sm:gap-x-4">
      <span className="flex min-h-6 min-w-0 items-center gap-1.5">
        {own ? (
          <>
            {/* Named like the gateways beside it, so which address is the
                server's own is not left to position. */}
            <span className="text-muted-foreground shrink-0 text-xs">
              Server
            </span>
            <Address url={own} copyLabel={`Copy ${server.name} address`} />
          </>
        ) : addresses?.privateAddressWithheld ? (
          // The runtime serves it on the private network, whose host only an
          // organization admin may read: an address exists, it is not shown.
          <span className="text-muted-foreground truncate text-xs">
            Its address is on your private network, which only organization
            admins can see
          </span>
        ) : (
          // Said only once it is known: until then the line waits, empty.
          addresses && (
            <span className="text-muted-foreground truncate text-xs">
              No usable address of its own
            </span>
          )
        )}
      </span>
      {gateways.length > 0 && (
        <span
          className={cn(
            "border-border flex min-w-0 flex-wrap items-center gap-1.5 sm:flex-nowrap sm:border-l sm:pl-4",
            // The one control has nothing to give: the server's address
            // shortens instead.
            !only && "sm:shrink-0",
          )}
        >
          <span className="text-muted-foreground shrink-0 text-xs">
            {/* The runtime says these gateways serve the server and admit
                the agent, so the agent can call it through them. */}
            Also through
          </span>
          {only ? (
            <>
              <GatewayLink
                gateway={only}
                projectSlug={server.projectSlug}
                className="max-w-56 sm:min-w-16"
              />
              <Address
                url={only.address.url}
                copyLabel={`Copy ${only.name} gateway address`}
                beside
              />
            </>
          ) : (
            <GatewayList
              gateways={gateways}
              projectSlug={server.projectSlug}
              label={`Gateways the agent can call ${server.name} through`}
            />
          )}
        </span>
      )}
      {depends.length > 0 && (
        <NamedGateways
          gateways={depends}
          projectSlug={server.projectSlug}
          one="depends on the agent's credential"
          several={`${depends.length} gateways depend on the agent's credential`}
          label={`Gateways that let the agent call ${server.name} depending on its credential`}
          title="This agent isn't tied to a project, so whether a gateway lets it in depends on the project its credential is limited to."
        />
      )}
      {signIn.length > 0 && (
        <NamedGateways
          gateways={signIn}
          projectSlug={server.projectSlug}
          one="depends on the server's sign-in"
          several={`${signIn.length} gateways depend on the server's sign-in`}
          label={`Gateways that serve ${server.name} depending on its sign-in`}
          title="This gateway doesn't sign callers in, so whether a call through it reaches the server depends on the server's own sign-in."
        />
      )}
      {/* Named beside the usable routes too: a reader can tell a gateway
          serves the server but turns this agent away. */}
      {closed.length > 0 && (
        <NamedGateways
          gateways={closed}
          projectSlug={server.projectSlug}
          one="does not admit this agent"
          several={
            gateways.length === 0 && depends.length === 0 && signIn.length === 0
              ? `${closed.length} gateways serve it, none admit this agent`
              : `${closed.length} more gateways do not admit this agent`
          }
          label={`Gateways that serve ${server.name} but do not admit this agent`}
        />
      )}
    </div>
  );
}

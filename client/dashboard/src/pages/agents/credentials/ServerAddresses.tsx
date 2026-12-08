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
import {
  type GatewayAddress,
  useReachableAddresses,
} from "./useGatewayAddresses";
import type { InventoryServer } from "./useServerInventory";
import { useServerGateways } from "./useServerGateways";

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
}: {
  gateways: GatewayAddress[];
  projectSlug: string;
  /** Names the list for a screen reader, which lands inside it. */
  label: string;
}): JSX.Element {
  const list = useRef<HTMLUListElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button variant="tertiary" size="xs" className="h-6 shrink-0 px-1.5">
          {gateways.length} gateways
          <ChevronDown className="size-3" aria-hidden="true" />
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
              <span className="flex items-start gap-1.5">
                <Address
                  url={gateway.url}
                  copyLabel={`Copy ${gateway.name} gateway address`}
                  wrap
                />
              </span>
            </li>
          ))}
        </ul>
      </PopoverContent>
    </Popover>
  );
}

const EMPTY: never[] = [];

/**
 * Every address an agent can call one of its servers at: the server's own,
 * then each gateway that serves it. One line of fixed height, so a row is the
 * same size before the gateways are known as after, and a server no gateway
 * serves shows only its own address. Everything on the line gives way before
 * a control is pushed off its end. A narrow screen has no room for one line,
 * so there the gateways go under the address.
 */
export function ServerAddresses({
  server,
}: {
  server: InventoryServer;
}): JSX.Element {
  const members = useServerGateways(server.projectSlug);
  // A gateway does not serve a member that has no slug (some older servers),
  // though it still lists it as a member.
  const serving = server.slug ? members.get(server.id) : undefined;
  const {
    server: own,
    gateways,
    settled,
  } = useReachableAddresses(server, serving ?? EMPTY);
  const only = gateways.length === 1 ? gateways[0] : undefined;
  return (
    <div className="flex min-w-0 flex-col gap-y-1 sm:h-6 sm:flex-row sm:items-center sm:gap-x-4 sm:overflow-hidden">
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
        ) : (
          // Said only once it is known: until then the line waits, empty.
          settled && (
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
            {/* What is known is that the gateway serves the server. Whether
                it admits this agent is the runtime's to say, so the words
                claim no more. */}
            Served by
          </span>
          {only ? (
            <>
              <GatewayLink
                gateway={only}
                projectSlug={server.projectSlug}
                className="max-w-56 sm:min-w-16"
              />
              <Address
                url={only.url}
                copyLabel={`Copy ${only.name} gateway address`}
                beside
              />
            </>
          ) : (
            <GatewayList
              gateways={gateways}
              projectSlug={server.projectSlug}
              label={`Gateways that serve ${server.name}`}
            />
          )}
        </span>
      )}
    </div>
  );
}

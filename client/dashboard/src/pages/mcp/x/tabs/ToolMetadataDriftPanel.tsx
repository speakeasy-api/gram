import { Spinner } from "@/components/ui/Spinner";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import { Text } from "@/components/ui/Text";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import { RefreshCw } from "lucide-react";
import { useState } from "react";
import {
  type FieldChange,
  type MetadataField,
  type ToolDrift,
} from "./toolMetadataSync";
import type { SyncToolMetadataOptions } from "./useSyncToolMetadata";

const FIELD_LABELS: Record<MetadataField, string> = {
  title: "Title",
  readOnlyHint: "Read-only",
  destructiveHint: "Destructive",
  idempotentHint: "Idempotent",
  openWorldHint: "Open world",
};

/**
 * Diff colours, as explicit palette values rather than the semantic tokens.
 * Moonshine defines --success and --warning as BACKGROUND tokens (green-100 /
 * orange-100 in light mode, with separate -foreground counterparts), so
 * `text-success` paints near-white text; only --destructive is text-weight.
 * Using the palette directly keeps the before/after pair legible and balanced
 * in both themes.
 */
/**
 * The leading marker for each row: one character, coloured by drift kind.
 *
 * Mind which token is the text colour — `--success` and `--warning` are
 * BACKGROUND tokens (green-100 / orange-100 in light mode) whose readable
 * counterpart is `-foreground`, while `--destructive` is itself text-weight and
 * its `-foreground` is the pale colour for text sitting ON destructive fill.
 * Hence the asymmetry below; both halves are design-system tokens.
 */
const DRIFT_MARKERS: Record<
  ToolDrift["kind"],
  { symbol: string; label: string; className: string }
> = {
  new: { symbol: "+", label: "New", className: "text-success-foreground" },
  changed: {
    symbol: "~",
    label: "Changed",
    className: "text-warning-foreground",
  },
  removed: { symbol: "−", label: "Removed", className: "text-destructive" },
};

/** Render an unset hint as an em dash so it reads differently from `false`. */
function formatValue(value: string | boolean | undefined): string {
  if (value === undefined) return "—";
  if (typeof value === "boolean") return String(value);
  return value;
}

/**
 * Shows how Speakeasy's stored tool metadata differs from what the live MCP session
 * advertises, and offers to reconcile it.
 *
 * The session is authoritative, so every row reads as "what syncing would do".
 * Rendered only for viewers who can write, once a stored record exists.
 */
export function ToolMetadataDriftPanel({
  drift,
  onSync,
  isSyncing,
}: {
  drift: ToolDrift[];
  onSync: (options?: SyncToolMetadataOptions) => void;
  isSyncing: boolean;
}): JSX.Element | null {
  const [removeUnlisted, setRemoveUnlisted] = useState(false);

  if (drift.length === 0) return null;

  const removing = drift.filter((d) => d.kind === "removed").length;
  const willRemove = removing > 0 && removeUnlisted;

  return (
    <div className="border-border mb-5 border">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b px-4 py-2">
        <Text small as="p" className="text-muted-foreground">
          Syncing saves what the server lists now, for everyone in this project.
          {removing > 0 ? (
            willRemove ? (
              <>
                {" "}
                <span className="text-destructive">
                  It removes {removing} {removing === 1 ? "tool" : "tools"} not
                  listed in this session.
                </span>
              </>
            ) : (
              <>
                {" "}
                {removing} {removing === 1 ? "tool" : "tools"} not listed in
                this session (for example when hidden by session consent or
                caller permissions) will be kept unless selected below.
              </>
            )
          ) : null}
        </Text>
        <SimpleTooltip tooltip="Updates Speakeasy's saved copy of these tools and their labels, such as read-only and destructive, to match the server.">
          <Button
            variant="secondary"
            size="sm"
            className="font-sans text-[13px] font-medium tracking-normal normal-case"
            disabled={isSyncing}
            onClick={() => onSync({ removeUnlisted: willRemove })}
          >
            <Button.LeftIcon>
              {isSyncing ? (
                <Spinner className="mr-0 size-4" />
              ) : (
                <RefreshCw className="size-4" />
              )}
            </Button.LeftIcon>
            <Button.Text>
              {isSyncing ? "Syncing tool list" : "Sync tool list"}
            </Button.Text>
          </Button>
        </SimpleTooltip>
      </div>

      {removing > 0 ? (
        <label className="border-border text-muted-foreground flex cursor-pointer items-center gap-2 border-b px-4 py-2 text-xs">
          <Checkbox
            checked={removeUnlisted}
            disabled={isSyncing}
            onCheckedChange={(checked) => setRemoveUnlisted(checked === true)}
          />
          <span>
            Also remove {removing} {removing === 1 ? "tool" : "tools"} not
            listed in this session
          </span>
        </label>
      ) : null}

      <ul className="divide-border divide-y">
        {drift.map((entry) => (
          <DriftRow
            key={entry.toolName}
            entry={entry}
            willRemove={willRemove}
          />
        ))}
      </ul>
    </div>
  );
}

/**
 * One tool per line: marker, name, then what syncing changes. The three columns
 * use the same track sizes on every row so they read as a table, and the detail
 * column scrolls rather than wrapping so a tool with several changed hints
 * still occupies a single line.
 */
function DriftRow({
  entry,
  willRemove,
}: {
  entry: ToolDrift;
  willRemove: boolean;
}): JSX.Element {
  return (
    <li className="hover:bg-muted/50 grid grid-cols-[0.75rem_minmax(0,14rem)_minmax(0,1fr)] items-baseline gap-x-3 px-4 py-1.5 transition-colors">
      <DriftMarker kind={entry.kind} />
      <Text
        mono
        small
        as="span"
        className={cn(
          "truncate",
          entry.kind === "removed" &&
            (willRemove
              ? "text-muted-foreground line-through"
              : "text-muted-foreground"),
        )}
        title={entry.toolName}
      >
        {entry.toolName}
      </Text>

      {entry.kind === "changed" ? (
        <span className="flex gap-x-3 overflow-x-auto whitespace-nowrap">
          {entry.changes.map((change) => (
            <ChangeChip key={change.field} change={change} />
          ))}
        </span>
      ) : entry.kind === "new" ? (
        // Worth saying, because it already happened without the user asking.
        <Text muted small as="span" className="truncate">
          recorded automatically
        </Text>
      ) : !willRemove ? (
        <Text muted small as="span" className="truncate">
          not listed in this session · kept unless selected above
        </Text>
      ) : null}
    </li>
  );
}

/**
 * `field old new` — the superseded value struck through and untinted so it
 * recedes, the incoming value filled so the outcome is what catches the eye.
 */
function ChangeChip({ change }: { change: FieldChange }): JSX.Element {
  return (
    <span className="flex shrink-0 items-baseline gap-1 text-xs">
      <span className="text-muted-foreground">
        {FIELD_LABELS[change.field]}
      </span>
      <Badge variant="destructive" size="sm">
        <Badge.Text className="font-mono line-through">
          {formatValue(change.stored)}
        </Badge.Text>
      </Badge>
      <Badge variant="success" size="sm" background>
        <Badge.Text className="font-mono">
          {formatValue(change.advertised)}
        </Badge.Text>
      </Badge>
    </span>
  );
}

function DriftMarker({ kind }: { kind: ToolDrift["kind"] }): JSX.Element {
  const { symbol, label, className } = DRIFT_MARKERS[kind];

  return (
    <span
      aria-label={label}
      title={label}
      className={cn(
        "shrink-0 text-center font-mono text-sm font-medium",
        className,
      )}
    >
      {symbol}
    </span>
  );
}

import { Spinner } from "@/components/ui/Spinner";
import { RiskContentNotice } from "./RiskContentNotice";
import { useRiskContentRestricted } from "./use-risk-content-restricted";
import { Eye, EyeOff, Lock } from "lucide-react";
import { cn } from "@/lib/utils";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import { CodeBlock } from "@/components/code";
import { Dialog } from "@/components/ui/Dialog";
import { RULE_CATEGORY_META } from "./policy-data";
import {
  getCategoryForFinding,
  getRuleTitleFallback,
  isJudgeSource,
  SEVERITY_RATING_LABEL,
  scoreToRating,
  type SeverityRating,
} from "./risk-utils";
import { isLlmAnalyzerRuleId } from "./rule-ids";
import { Badge } from "@/components/ui/Badge";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import {
  RevealAllContext,
  useRevealAll,
  type RevealAllContextValue,
} from "./reveal-all-context";
import { useRBAC } from "@/hooks/useRBAC";
import {
  hasRevealableEvent,
  REVEAL_DENIED_REASON,
  isRedactionFingerprint,
  REVEAL_SCOPE,
  revealTarget,
  useCanRevealFinding,
  useUnmaskedMatch,
} from "./unmask";

export function CategoryLabel({
  source,
  ruleId,
}: {
  source?: string;
  ruleId?: string;
}): JSX.Element {
  const category = getCategoryForFinding(source, ruleId);
  const meta = category
    ? RULE_CATEGORY_META[category]
    : RULE_CATEGORY_META.custom;
  return (
    <span
      className="block min-w-0 truncate"
      title={`${meta.label}: ${meta.description}`}
    >
      <Badge variant="neutral" className="max-w-full">
        {/* The ellipsis needs overflow:hidden, but Badge.Text's default box
            hugs the glyph ink (leading-none plus cap/alphabetic
            text-box-trim), so clipping there shaves the letters themselves.
            Disable the trim and open up the line box on this truncating
            instance so the ink never crosses the clip edge. */}
        <Badge.Text className="min-w-0 truncate leading-normal [text-box-trim:none]">
          {meta.label}
        </Badge.Text>
      </Badge>
    </span>
  );
}

// Renders a rule id with a tooltip-quality fallback when the dashboard
// hasn't seen this rule before. The backend may roll out new gitleaks,
// presidio, or prompt_injection rules independently of the dashboard, so
// every snake_case id needs to display legibly without a code change.
//
// Renders as the secondary line under a CategoryLabel, so it renders nothing
// when there is no rule worth naming: judge sources own a single rule whose
// name restates the category badge above it, and a finding with no rule id has
// nothing to show. Omitting the line is what keeps the merged cell clean; a
// placeholder would read as missing data.
export function RuleLabel({
  source,
  ruleId,
}: {
  source?: string;
  ruleId?: string;
}): JSX.Element | null {
  if (!ruleId || isJudgeSource(source)) return null;
  const title = getRuleTitleFallback(ruleId);
  // The LLM analyzer's ids name the engine (`secret.llm`), which is the one
  // thing this line must not surface — the tooltip repeats the label instead.
  return (
    <span
      className="truncate font-mono text-xs"
      title={isLlmAnalyzerRuleId(ruleId) ? title : ruleId}
    >
      {title}
    </span>
  );
}

// Severity badge for a finding or policy. The score is a policy attribute; a
// finding resolves it from its owning policy. Variant maps to the qualitative
// band so the color scales with risk. Renders nothing when the score is absent
// (e.g. a finding whose policy hasn't loaded yet).
// Moonshine's badge palette has no distinct "orange", so High and Critical both
// map to destructive — the label text / numeric score still distinguishes them.
const SEVERITY_BADGE_VARIANT: Record<
  SeverityRating,
  "success" | "warning" | "destructive"
> = {
  low: "success",
  medium: "warning",
  high: "destructive",
  critical: "destructive",
};

export function SeverityBadge({
  score,
  className,
}: {
  score: number | undefined;
  className?: string;
}): JSX.Element | null {
  if (score == null) return null;
  const rating = scoreToRating(score);
  return (
    <SimpleTooltip
      tooltip={`${SEVERITY_RATING_LABEL[rating]} severity · score ${score.toFixed(1)}`}
    >
      <Badge variant={SEVERITY_BADGE_VARIANT[rating]} className={className}>
        <Badge.Text>{SEVERITY_RATING_LABEL[rating]}</Badge.Text>
      </Badge>
    </SimpleTooltip>
  );
}
export function RevealAllProvider({
  children,
}: {
  children: ReactNode;
}): JSX.Element {
  const [revealAll, setRevealAllState] = useState(false);
  const [generation, setGeneration] = useState(0);
  const setRevealAll = useCallback((next: boolean) => {
    setRevealAllState(next);
    setGeneration((g) => g + 1);
  }, []);
  const value = useMemo<RevealAllContextValue>(
    () => ({ revealAll, setRevealAll, generation }),
    [revealAll, setRevealAll, generation],
  );
  return (
    <RevealAllContext.Provider value={value}>
      {children}
    </RevealAllContext.Provider>
  );
}

export function RevealAllToggle({
  className,
}: {
  className?: string;
}): JSX.Element | null {
  const { hasScope } = useRBAC();
  const restricted = useRiskContentRestricted();
  const ctx = useRevealAll();
  if (!ctx) return null;
  if (restricted) return <RiskContentNotice />;
  // No point offering a reveal-all control when every value stays masked.
  if (!hasScope(REVEAL_SCOPE)) return null;
  const { revealAll, setRevealAll } = ctx;
  return (
    <SimpleTooltip
      tooltip={revealAll ? "Hide all matches" : "Reveal all matches"}
    >
      <button
        type="button"
        onClick={() => setRevealAll(!revealAll)}
        aria-pressed={revealAll}
        aria-label={revealAll ? "Hide all matches" : "Reveal all matches"}
        className={
          className ??
          "border-border hover:bg-muted text-muted-foreground inline-flex h-9 items-center gap-2 border px-3 text-sm transition-colors"
        }
      >
        {revealAll ? <Eye className="size-4" /> : <EyeOff className="size-4" />}
        <span>{revealAll ? "Hide all" : "Reveal all"}</span>
      </button>
    </SimpleTooltip>
  );
}

// The inline red redaction chip for a masked value inside a dark payload block
// or a transcript excerpt. Shared by the finding drawer's payload and context
// views so masked spans read identically everywhere.
export function RedactionChip({
  label,
  title,
  locked = false,
  selected = false,
  onClick,
}: {
  label: string;
  /** Usually the redaction fingerprint. */
  title?: string;
  /** The caller lacks chat:read, so the value can never be revealed. */
  locked?: boolean;
  /** Outlines the chip for the finding currently in view. */
  selected?: boolean;
  onClick?: () => void;
}): JSX.Element {
  const className = cn(
    "bg-destructive inline-flex items-center gap-1 px-1.5 align-[1px] font-mono text-[10px] leading-[1.6] tracking-[0.06em] text-white uppercase",
    selected &&
      "outline-1 outline-offset-2 outline-[var(--color-feedback-orange-400)] outline-solid",
    onClick && "hover:bg-destructive/80 cursor-pointer",
  );
  const content = (
    <>
      {locked && (
        <Lock
          role="img"
          aria-label={REVEAL_DENIED_REASON}
          className="size-2.5 shrink-0"
        />
      )}
      <span>{label}</span>
    </>
  );
  if (!onClick) {
    return (
      <span className={className} title={title}>
        {content}
      </span>
    );
  }
  return (
    <button
      type="button"
      className={className}
      title={title}
      onClick={(e) => {
        e.stopPropagation();
        onClick();
      }}
    >
      {content}
    </button>
  );
}

// A revealed flagged value: orange underline with a wash that is stronger for
// the finding currently in view.
export function RevealedSpan({
  children,
  selected = false,
  onClick,
}: {
  children: ReactNode;
  selected?: boolean;
  onClick?: () => void;
}): JSX.Element {
  const className = cn(
    "border-b border-[var(--color-feedback-orange-400)] px-px",
    selected
      ? "bg-[var(--color-feedback-orange-400)]/32"
      : "bg-[var(--color-feedback-orange-400)]/12",
  );
  if (!onClick) return <span className={className}>{children}</span>;
  return (
    <button
      type="button"
      className={cn(className, "cursor-pointer text-left")}
      onClick={(e) => {
        e.stopPropagation();
        onClick();
      }}
    >
      {children}
    </button>
  );
}

export function WithheldContentLabel({
  label = "Withheld",
  contrast = false,
  wrap = false,
}: {
  label?: string;
  contrast?: boolean;
  wrap?: boolean;
}): JSX.Element {
  return (
    <span
      className={cn(
        "inline-flex max-w-full min-w-0 gap-1 text-xs",
        wrap ? "items-start" : "items-center",
        contrast ? "text-background/70" : "text-muted-foreground",
      )}
    >
      <Lock aria-hidden="true" className="h-3 w-3 shrink-0" />
      <span className="min-w-0 truncate">{label}</span>
    </span>
  );
}

export function MaskedMatch({
  resultId,
  matchRedacted,
  chatId,
  contentWithheld,
  tone = "default",
  wrap = false,
}: {
  resultId: string | undefined;
  matchRedacted: string | undefined;
  /** The finding's chat, for the grant check when the server gave no answer. */
  chatId?: string;
  /** The server's answer on whether this caller may read the content. */
  contentWithheld?: boolean;
  /**
   * "contrast" renders for a dark code-block backdrop (the Watchdog drawer's
   * evidence card): the masked state becomes a red redaction chip and the
   * revealed value flips to the backdrop's inverse text color.
   */
  tone?: "default" | "contrast";
  /**
   * Soft-wrap the revealed value instead of scrolling it horizontally. Use in
   * detail surfaces (drawers) where the full value should stay visible; table
   * cells keep the default single-line scroll so row heights stay stable.
   */
  wrap?: boolean;
}): JSX.Element {
  const contrast = tone === "contrast";
  const { hasScope } = useRBAC();
  const restricted = useRiskContentRestricted();
  const canReveal = useCanRevealFinding(chatId, contentWithheld);
  const ctx = useRevealAll();
  const generation = ctx?.generation;
  const revealAll = ctx?.revealAll ?? false;
  const [revealed, setRevealed] = useState(revealAll);
  const { value, evidenceNotStored, isLoading, reveal } = useUnmaskedMatch(
    resultId ?? "",
  );
  // Only sync when the global toggle actually fires (generation changes).
  // Depending on the context object would clobber per-row clicks on every
  // render. Starts at `undefined` (never equal to a real generation number)
  // rather than the current `generation`, so a row that mounts *after*
  // "reveal all" is already on (e.g. a paginated page loading more rows)
  // runs this sync once on mount and picks up the active reveal-all
  // state, instead of staying masked until the next explicit toggle.
  const lastSyncedGeneration = useRef<number | undefined>(undefined);
  useEffect(() => {
    if (generation === undefined) return;
    if (lastSyncedGeneration.current === generation) return;
    // Leave an active reveal-all pending until the row is readable, so it
    // applies once access arrives.
    if (revealAll && !canReveal) return;
    lastSyncedGeneration.current = generation;
    setRevealed(revealAll);
    if (revealAll) reveal();
  }, [generation, revealAll, canReveal, reveal]);

  if (restricted) return <RiskContentNotice />;
  if (contentWithheld) {
    if (!hasScope(REVEAL_SCOPE, revealTarget(chatId))) {
      return (
        <LockedRedactedMatch
          matchRedacted={matchRedacted}
          contrast={contrast}
          wrap={wrap}
        />
      );
    }
    return <WithheldContentLabel contrast={contrast} wrap={wrap} />;
  }
  if (!resultId || !matchRedacted) return <span>-</span>;

  // Without chat:read the plaintext can never be revealed, so say which
  // permission is missing. Reveal-all must not flip this open.
  if (!canReveal) {
    return (
      <LockedRedactedMatch
        matchRedacted={matchRedacted}
        contrast={contrast}
        wrap={wrap}
      />
    );
  }

  if (evidenceNotStored) {
    return <EvidenceNotStored contrast={contrast} />;
  }

  if (!revealed || value === null) {
    return (
      <button
        type="button"
        className={cn(
          "inline-flex items-center gap-1 text-xs disabled:opacity-60",
          contrast
            ? "bg-destructive px-2 py-0.5 font-mono tracking-wide text-white uppercase hover:bg-destructive/80"
            : "text-muted-foreground hover:text-foreground",
        )}
        disabled={isLoading}
        onClick={(e) => {
          e.stopPropagation();
          setRevealed(true);
          reveal();
        }}
      >
        {isLoading ? (
          <Spinner className="mr-0 h-3 w-3" />
        ) : (
          <EyeOff className="h-3 w-3" />
        )}
        <span>{isLoading ? "Revealing…" : "Click to reveal"}</span>
      </button>
    );
  }

  const hide = (e: MouseEvent) => {
    e.stopPropagation();
    setRevealed(false);
  };

  return (
    <span
      className={cn(
        "inline-flex max-w-full min-w-0 gap-1",
        wrap ? "items-start" : "items-center",
      )}
    >
      <SimpleTooltip tooltip={value}>
        {/* Clicking the value hides it, unless the click ended a text selection. */}
        <span
          className={cn(
            "min-w-0 cursor-pointer font-mono text-xs",
            wrap
              ? "break-all whitespace-pre-wrap"
              : "overflow-x-auto whitespace-nowrap",
            contrast && "text-background",
          )}
          onClick={(e) => {
            if (window.getSelection()?.toString()) e.stopPropagation();
            else hide(e);
          }}
        >
          {value}
        </span>
      </SimpleTooltip>
      <SimpleTooltip tooltip="Hide">
        <button
          type="button"
          aria-label="Hide match"
          className={cn(
            "shrink-0",
            contrast
              ? "text-background/60 hover:text-background"
              : "text-muted-foreground hover:text-foreground",
          )}
          onClick={hide}
        >
          <Eye className="h-3 w-3" />
        </button>
      </SimpleTooltip>
    </span>
  );
}

function prettyJSON(s: string): string {
  try {
    return JSON.stringify(JSON.parse(s), null, 2);
  } catch {
    return s;
  }
}

// Shown for MCP findings recorded before evidence storage existed.
function EvidenceNotStored({
  contrast = false,
}: {
  contrast?: boolean;
}): JSX.Element {
  return (
    <span
      className={cn(
        "text-xs font-medium",
        contrast ? "text-background/70" : "text-muted-foreground",
      )}
    >
      Evidence not stored
    </span>
  );
}

// Static fingerprint for callers who lack chat:read. The lock explains why
// the plaintext stays withheld; the fingerprint itself is the reviewable
// token the list endpoints already ship as match_redacted. A value that is not
// a fingerprint (a partly masked match the list returned while access held) is
// left out.
function LockedRedactedMatch({
  matchRedacted,
  contrast = false,
  wrap = false,
}: {
  matchRedacted?: string;
  contrast?: boolean;
  wrap?: boolean;
}): JSX.Element {
  return (
    <SimpleTooltip
      tooltip={
        <span className="flex flex-col gap-1">
          <span>{REVEAL_DENIED_REASON}</span>
          {isRedactionFingerprint(matchRedacted) ? (
            <span className="font-mono opacity-70">{matchRedacted}</span>
          ) : null}
        </span>
      }
    >
      {/* Focusable so keyboard users can reach the fingerprint too. */}
      <span
        tabIndex={0}
        className={cn(
          "inline-flex max-w-full min-w-0 gap-1 text-xs",
          wrap ? "items-start" : "items-center",
          contrast ? "text-background/70" : "text-muted-foreground",
        )}
      >
        <Lock
          role="img"
          aria-label={REVEAL_DENIED_REASON}
          className="h-3 w-3 shrink-0"
        />
        <span className="min-w-0 truncate">
          Requires <span className="font-mono">{REVEAL_SCOPE}</span>
        </span>
      </span>
    </SimpleTooltip>
  );
}

// A judge rationale rendered for a cell that has no reveal affordance. Clamped
// to two lines rather than one: a rationale is a sentence or two, and a
// single-line clip leaves only the first few words.
function RationaleText({ text }: { text: string }): JSX.Element {
  return (
    <span className="line-clamp-2 min-w-0 text-xs" title={text}>
      {text}
    </span>
  );
}

// EventMatchDialog is the evidence cell for llm_judge / prompt_injection
// findings, whose "match" is the entire flagged event (a JSON payload with
// tool calls), not a one-line substring. The cell shows the judge's rationale
// (`risk_results.description`) inline, and opens the payload in a scrollable
// Dialog behind the same audited, chat:read-gated reveal as MaskedMatch.
//
// LLM analyzer findings take the same path: their `description` is the
// model's reasoning and their match is empty, so the server fingerprints it
// to the no-match sentinel and the cell reduces to the rationale alone, with
// no reveal affordance to open an event that was never stored.
//
// Rationale and match fields are withheld when contentWithheld is true,
// requiring enforced RBAC, chat:read, and sensitive content access.
export function EventMatchDialog({
  resultId,
  matchRedacted,
  rationale,
  chatId,
  contentWithheld,
}: {
  resultId: string | undefined;
  matchRedacted: string | undefined;
  rationale: string | undefined;
  chatId?: string;
  contentWithheld?: boolean;
}): JSX.Element {
  const { hasScope } = useRBAC();
  const restricted = useRiskContentRestricted();
  const canReveal = useCanRevealFinding(chatId, contentWithheld);
  const [open, setOpen] = useState(false);
  const { value, evidenceNotStored, isLoading, reveal } = useUnmaskedMatch(
    resultId ?? "",
  );

  const summary = rationale?.trim() ? rationale.trim() : null;

  if (contentWithheld) {
    if (restricted) return <RiskContentNotice />;
    if (!hasScope(REVEAL_SCOPE, revealTarget(chatId))) {
      return <LockedRedactedMatch matchRedacted={matchRedacted} />;
    }
    return <WithheldContentLabel />;
  }

  if (!resultId || !matchRedacted || !hasRevealableEvent(matchRedacted)) {
    return summary ? <RationaleText text={summary} /> : <span>-</span>;
  }

  if (restricted) {
    return (
      <span className="flex min-w-0 flex-col gap-1">
        {summary && <RationaleText text={summary} />}
        <RiskContentNotice />
      </span>
    );
  }

  // Without chat:read the event payload can never be revealed, so there's no
  // trigger to render. The rationale still stands on its own; with none, the
  // redacted fingerprint is the reviewable token (same as MaskedMatch).
  if (!canReveal) {
    if (summary) {
      return (
        <span className="flex min-w-0 items-center gap-1.5">
          <SimpleTooltip tooltip={REVEAL_DENIED_REASON}>
            <Lock
              role="img"
              aria-label={REVEAL_DENIED_REASON}
              className="text-muted-foreground h-3 w-3 shrink-0"
            />
          </SimpleTooltip>
          <RationaleText text={summary} />
        </span>
      );
    }
    return <LockedRedactedMatch matchRedacted={matchRedacted} />;
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (next) reveal();
      }}
    >
      <Dialog.Trigger asChild>
        <button
          type="button"
          className="text-muted-foreground hover:text-foreground flex min-w-0 items-center gap-1.5 text-left"
          onClick={(e) => e.stopPropagation()}
          title={
            summary
              ? `${summary}\n\nClick to view the flagged event.`
              : undefined
          }
        >
          <EyeOff className="h-3 w-3 shrink-0" />
          {summary ? (
            <span className="text-foreground line-clamp-2 min-w-0 text-xs">
              {summary}
            </span>
          ) : (
            <span className="text-xs">Click to reveal</span>
          )}
        </button>
      </Dialog.Trigger>
      <Dialog.Content className="sm:max-w-2xl">
        <Dialog.Header>
          <Dialog.Title>Flagged event</Dialog.Title>
          <Dialog.Description>
            The full event content that was flagged for this finding.
          </Dialog.Description>
        </Dialog.Header>
        {summary ? (
          <div className="bg-muted/40 space-y-1 border p-3">
            <div className="text-muted-foreground text-xs font-medium tracking-wide uppercase">
              Why this was flagged
            </div>
            <p className="text-sm">{summary}</p>
          </div>
        ) : null}
        {evidenceNotStored ? (
          <div className="text-muted-foreground py-8 text-sm">
            Evidence not stored
          </div>
        ) : value === null ? (
          <div className="text-muted-foreground flex items-center gap-2 py-8 text-sm">
            <Spinner className="mr-0" />
            <span>{isLoading ? "Revealing…" : "No event content."}</span>
          </div>
        ) : (
          <div className="max-h-[60vh] overflow-y-auto">
            <CodeBlock language="json">{prettyJSON(value)}</CodeBlock>
          </div>
        )}
      </Dialog.Content>
    </Dialog>
  );
}

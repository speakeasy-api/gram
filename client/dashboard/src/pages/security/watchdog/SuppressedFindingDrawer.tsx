import { Button } from "@/components/ui/Button";
import { RequireScope } from "@/components/require-scope";
import { Separator } from "@/components/ui/Separator";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Text } from "@/components/ui/Text";
import type { RiskExclusion } from "@gram/client/models/components/riskexclusion.js";
import type { RiskResult } from "@gram/client/models/components/riskresult.js";
import { format } from "date-fns/format";
import type { ReactNode } from "react";
import { MCPFindingContext } from "../MCPFindingContext";
import { isMCPFinding, type MCPFindingNames } from "../mcp-finding-context";
import { CategoryLabel } from "../risk-ui";
import {
  getRuleTitleFallback,
  isRationaleSource,
  isShadowMcpSource,
} from "../risk-utils";
import { isLlmAnalyzerRuleId } from "../rule-ids";
import { hasRevealableEvent, isRedactionFingerprint } from "../unmask";
import {
  isRestorable,
  suppressionDetail,
  suppressionReason,
  SUPPRESSION_REASON_LABEL,
} from "./suppressed-helpers";

const TIMESTAMP_FORMAT = "MMM d, yyyy h:mm a";

/**
 * Detail view for one suppressed finding. Deliberately read-only about the
 * finding itself: the active-signal drawer's "create exclusion" and "suppress"
 * actions have nothing to act on here — this finding is already suppressed —
 * so the only actions are the two that reverse or explain the suppression.
 */
export function SuppressedFindingDrawer({
  finding,
  exclusion,
  mcpFindingNames,
  onClose,
  onRestore,
  onViewRule,
  onViewSession,
}: {
  /** The finding to detail; null keeps the drawer closed. */
  finding: RiskResult | null;
  mcpFindingNames?: MCPFindingNames;
  /** The exclusion behind a rule suppression, when it still exists. */
  exclusion: RiskExclusion | undefined;
  onClose: () => void;
  onRestore: (id: string) => void;
  onViewRule: () => void;
  onViewSession: (chatId: string) => void;
}): JSX.Element {
  return (
    <Sheet
      open={finding !== null}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <SheetContent side="right" className="w-full overflow-y-auto sm:max-w-xl">
        {finding && (
          <>
            <SheetHeader>
              <SheetTitle>{getRuleTitleFallback(finding.ruleId)}</SheetTitle>
              <SheetDescription>
                Suppressed — this finding stays out of the risk score and every
                finding count until it is restored.
              </SheetDescription>
            </SheetHeader>
            <div className="space-y-6 px-4 pb-6">
              <SuppressionSection finding={finding} exclusion={exclusion} />
              <Separator />
              <FindingSection finding={finding} />
              <Separator />
              <EvidenceSection finding={finding} />
              <SessionSection
                finding={finding}
                mcpFindingNames={mcpFindingNames}
                onViewSession={onViewSession}
              />
            </div>
            <SheetFooter>
              <FindingActions
                finding={finding}
                onRestore={onRestore}
                onViewRule={onViewRule}
              />
            </SheetFooter>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

function DetailRow({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="flex flex-col gap-1">
      <span className="text-eyebrow">{label}</span>
      <div className="min-w-0 text-sm">{children}</div>
    </div>
  );
}

function SuppressionSection({
  finding,
  exclusion,
}: {
  finding: RiskResult;
  exclusion: RiskExclusion | undefined;
}): JSX.Element {
  const reason = suppressionReason(finding);
  const detail = suppressionDetail(finding, exclusion);
  return (
    <div className="space-y-4">
      <DetailRow label="Reason">{SUPPRESSION_REASON_LABEL[reason]}</DetailRow>
      {detail && (
        <DetailRow label={reason === "rule" ? "Exclusion rule" : "Note"}>
          <span className="font-mono break-all">{detail}</span>
        </DetailRow>
      )}
      {finding.suppressedAt && (
        <DetailRow label="Suppressed">
          {format(finding.suppressedAt, TIMESTAMP_FORMAT)}
        </DetailRow>
      )}
    </div>
  );
}

// The rule row shows the raw id so it can be pasted into an exclusion
// expression. The LLM analyzer's ids name the engine (`secret.llm`) and its
// single rule per category only restates the category above, so the row
// carries the rule's label instead. Its description is the model's reasoning
// for this one finding, which the row title says outright — as it does for a
// judge verdict — rather than the static rule blurb every other source stores.
function FindingSection({ finding }: { finding: RiskResult }): JSX.Element {
  const llmRule = isLlmAnalyzerRuleId(finding.ruleId);
  return (
    <div className="space-y-4">
      <DetailRow label="Category">
        <CategoryLabel source={finding.source} ruleId={finding.ruleId} />
      </DetailRow>
      {finding.ruleId && (
        <DetailRow label="Rule">
          {llmRule ? (
            getRuleTitleFallback(finding.ruleId)
          ) : (
            <span className="font-mono break-all">{finding.ruleId}</span>
          )}
        </DetailRow>
      )}
      {finding.contentWithheld ? (
        <DetailRow
          label={
            isRationaleSource(finding.source)
              ? "Why this was flagged"
              : "Description"
          }
        >
          <Text small muted>
            Withheld in this session.
          </Text>
        </DetailRow>
      ) : (
        finding.description && (
          <DetailRow
            label={
              isRationaleSource(finding.source)
                ? "Why this was flagged"
                : "Description"
            }
          >
            {finding.description}
          </DetailRow>
        )
      )}
      {finding.confidence != null && (
        <DetailRow label="Confidence">
          {finding.confidence.toFixed(2)}
        </DetailRow>
      )}
      <DetailRow label="Detected">
        {format(finding.createdAt, TIMESTAMP_FORMAT)}
      </DetailRow>
    </div>
  );
}

/**
 * The redacted match fingerprint, with no reveal affordance. The unmask
 * endpoint refuses suppressed findings outright (its query filters
 * `excluded_at IS NULL` and `false_positive_at IS NULL`), so the
 * click-to-reveal control the other finding surfaces use would be a button
 * that can never succeed here.
 *
 * Findings with nothing behind the fingerprint are skipped entirely, on the
 * same test the Risk Events cells use: a prompt-based policy records the
 * judge's verdict rather than a span of the message, and the server redacts
 * that absent match to a sentinel. Rendering it would show the reader a
 * placeholder where they'd expect evidence.
 */
function EvidenceSection({ finding }: { finding: RiskResult }): JSX.Element {
  if (finding.contentWithheld) {
    return (
      <div className="space-y-4">
        <DetailRow
          label={isShadowMcpSource(finding.source) ? "Server" : "Match"}
        >
          <Text small muted>
            Withheld in this session.
          </Text>
        </DetailRow>
      </div>
    );
  }
  if (!hasRevealableEvent(finding.matchRedacted)) return <></>;
  const verbatim = isVerbatimIdentifier(finding);
  const guidance = verbatim ? null : revealGuidance(finding);
  return (
    <div className="space-y-4">
      <DetailRow label={verbatim ? "Server" : "Match"}>
        <span className="border-border inline-block max-w-full font-mono text-xs break-all">
          {finding.matchRedacted}
        </span>
      </DetailRow>
      {guidance && (
        <Text small muted>
          {guidance}
        </Text>
      )}
    </div>
  );
}

/**
 * Whether the value on screen is the real thing rather than a fingerprint of
 * it. Shadow MCP is the only source whose match is passed through verbatim (a
 * server URL or command identifier, not captured content) — but only for rows
 * written since that carve-out landed. Older ones still carry a redaction
 * fingerprint, so the source has to be checked together with the value's shape,
 * or a fingerprint gets labelled as a server and its guidance dropped.
 */
function isVerbatimIdentifier(finding: RiskResult): boolean {
  return (
    isShadowMcpSource(finding.source) &&
    !isRedactionFingerprint(finding.matchRedacted)
  );
}

/**
 * Why the value stays hidden, and what the reader can do about it — which
 * differs by suppression: restoring is an action they have here, while a rule
 * suppression outlives any single finding and has to be changed at the rule.
 */
function revealGuidance(finding: RiskResult): string {
  if (suppressionReason(finding) === "rule") {
    return "The matched value stays hidden while an exclusion rule suppresses this finding. Change the rule to surface it again.";
  }
  return "The matched value can't be revealed while the finding is suppressed. Restore it first.";
}

function SessionSection({
  finding,
  onViewSession,
  mcpFindingNames,
}: {
  finding: RiskResult;
  onViewSession: (chatId: string) => void;
  mcpFindingNames?: MCPFindingNames;
}): JSX.Element {
  if (isMCPFinding(finding)) {
    return (
      <>
        <Separator />
        <DetailRow label="MCP context">
          <MCPFindingContext
            showOutcome
            finding={finding}
            names={mcpFindingNames}
          />
        </DetailRow>
      </>
    );
  }
  const chatId = finding.chatId;
  if (!chatId) return <></>;
  return (
    <>
      <Separator />
      <div className="space-y-4">
        <DetailRow label="Session">
          {finding.contentWithheld ? (
            <Text small muted>
              Withheld in this session.
            </Text>
          ) : (
            <span className="truncate">{finding.chatTitle ?? "Untitled"}</span>
          )}
        </DetailRow>
        <Button
          variant="secondary"
          size="sm"
          onClick={() => onViewSession(chatId)}
        >
          <Button.Text>View session</Button.Text>
        </Button>
      </div>
    </>
  );
}

function FindingActions({
  finding,
  onRestore,
  onViewRule,
}: {
  finding: RiskResult;
  onRestore: (id: string) => void;
  onViewRule: () => void;
}): JSX.Element {
  if (!isRestorable(finding)) {
    return (
      <Button variant="secondary" onClick={onViewRule}>
        <Button.Text>View rule</Button.Text>
      </Button>
    );
  }
  return (
    <RequireScope scope="org:admin" level="component">
      <Button variant="primary" onClick={() => onRestore(finding.id)}>
        <Button.Text>Restore</Button.Text>
      </Button>
    </RequireScope>
  );
}

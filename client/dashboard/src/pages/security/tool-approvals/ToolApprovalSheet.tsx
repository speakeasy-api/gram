import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { Spinner } from "@/components/ui/Spinner";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Label } from "@/components/ui/Label";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Text } from "@/components/ui/Text";
import { TextArea } from "@/components/ui/Textarea";
import type { AccessMember } from "@gram/client/models/components/accessmember.js";
import type { RiskPolicyApproval } from "@gram/client/models/components/riskpolicyapproval.js";
import { useProjectSlugForRequests } from "@/contexts/Sdk";
import { useRiskDecideApprovalMutation } from "@gram/client/react-query/riskDecideApproval.js";
import { invalidateAllRiskGetApproval } from "@gram/client/react-query/riskGetApproval.js";
import { invalidateAllRiskListApprovals } from "@gram/client/react-query/riskListApprovals.js";
import { useQueryClient } from "@tanstack/react-query";
import { format } from "date-fns/format";
import { useId, useState } from "react";
import { toast } from "sonner";
import {
  approvalRequester,
  approvalStatusBadge,
  requesterLabel,
} from "./approval-labels";

type Decision = "approve" | "deny";

function DetailRow({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}): JSX.Element {
  return (
    <div className="grid grid-cols-[120px_minmax(0,1fr)] gap-3 py-1.5">
      {/* Argument names are arbitrary, so a long one wraps in its column. */}
      <Text small muted className="break-words">
        {label}
      </Text>
      <div className="min-w-0 text-sm">{children}</div>
    </div>
  );
}

/**
 * One argument value. Text reads as text; numbers, booleans and nested values
 * read as code, so a string "true" and the boolean true look different.
 */
function ArgumentValue({ value }: { value: unknown }): JSX.Element {
  if (typeof value === "string") {
    return <span className="break-words whitespace-pre-wrap">{value}</span>;
  }
  if (value !== null && typeof value === "object") {
    return (
      <pre className="bg-muted/40 overflow-x-auto p-2 font-mono text-xs whitespace-pre-wrap">
        {JSON.stringify(value, null, 2)}
      </pre>
    );
  }
  return <code className="font-mono text-xs">{String(value)}</code>;
}

/**
 * The call's arguments as a card with one row per argument, in the same
 * layout as the request details.
 */
function ArgumentsCard({
  args,
}: {
  args: Record<string, unknown>;
}): JSX.Element {
  const entries = Object.entries(args).sort(([a], [b]) => a.localeCompare(b));
  if (entries.length === 0) {
    return (
      <section className="border-border border p-3">
        <Text small muted>
          This call has no arguments.
        </Text>
      </section>
    );
  }
  return (
    <section className="border-border border p-3">
      {entries.map(([key, value]) => (
        <DetailRow key={key} label={key}>
          <ArgumentValue value={value} />
        </DetailRow>
      ))}
    </section>
  );
}

/**
 * One tool approval request: what was called, with what, and why, and, for
 * an approver while it is pending, Approve once and Deny. The same decision
 * as the Slack card; only listed approvers see the buttons.
 */
export function ToolApprovalSheet({
  approval,
  members,
  onOpenChange,
}: {
  approval: RiskPolicyApproval | null;
  members: AccessMember[];
  onOpenChange: (open: boolean) => void;
}): JSX.Element {
  return (
    <Sheet open={approval !== null} onOpenChange={onOpenChange}>
      <SheetContent className="flex flex-col sm:max-w-xl">
        {/* Keyed by request, so a draft note never carries over to the next
            request opened. */}
        {approval ? (
          <ToolApprovalDetails
            key={approval.id}
            approval={approval}
            members={members}
            onDecided={() => onOpenChange(false)}
          />
        ) : null}
      </SheetContent>
    </Sheet>
  );
}

function ToolApprovalDetails({
  approval,
  members,
  onDecided,
}: {
  approval: RiskPolicyApproval;
  members: AccessMember[];
  onDecided: () => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const noteID = useId();
  const isSupportSession = useIsSupportSession();
  const canDecide = approval.canDecide && !isSupportSession;
  const [note, setNote] = useState("");
  const [pending, setPending] = useState<Decision | null>(null);
  const gramProject = useProjectSlugForRequests();
  const mutation = useRiskDecideApprovalMutation({
    onSuccess: (decided) => {
      void invalidateAllRiskListApprovals(queryClient);
      void invalidateAllRiskGetApproval(queryClient);
      toast.success(
        decided.status === "approved"
          ? `Approved one call to ${decided.toolName}`
          : `Denied the call to ${decided.toolName}`,
      );
      onDecided();
    },
    onError: (error) => {
      toast.error(error.message || "The decision could not be saved.");
    },
    onSettled: () => setPending(null),
  });

  const decide = (decision: Decision) => {
    setPending(decision);
    mutation.mutate({
      request: {
        // The same project the queue listed, so the decision never lands
        // on the project the provider would guess from the path.
        gramProject,
        riskPolicyApprovalDecisionRequestBody: {
          id: approval.id,
          decision,
          ...(note.trim() ? { note: note.trim() } : {}),
        },
      },
    });
  };

  const status = approvalStatusBadge(approval.status);
  const requester = approvalRequester(approval, members);
  return (
    <>
      <SheetHeader>
        <SheetTitle className="font-mono">{approval.toolName}</SheetTitle>
        <SheetDescription>Held by {approval.policyName}</SheetDescription>
      </SheetHeader>
      <div className="flex-1 space-y-4 overflow-y-auto px-4">
        <section className="border-border border p-3">
          <DetailRow label="Status">
            <Badge variant={status.variant}>
              <Badge.Text>{status.label}</Badge.Text>
            </Badge>
          </DetailRow>
          <DetailRow label="Requested by">
            {requester.name}
            {requester.owner ? (
              <Text small muted>
                Agent of {requester.owner}
              </Text>
            ) : null}
          </DetailRow>
          {approval.serverName ? (
            <DetailRow label="Server">{approval.serverName}</DetailRow>
          ) : null}
          <DetailRow label="Reason">
            {approval.contentWithheld ? (
              <Text small muted>
                Withheld in this session.
              </Text>
            ) : (
              (approval.reason ?? (
                <Text small muted>
                  The agent has not requested approval yet.
                </Text>
              ))
            )}
          </DetailRow>
          <DetailRow label="Covers">One retry of this exact call</DetailRow>
          <DetailRow label="Held">
            {format(approval.createdAt, "PPp")}
          </DetailRow>
          {approval.expiresAt ? (
            <DetailRow label="Expires">
              {format(approval.expiresAt, "PPp")}
            </DetailRow>
          ) : null}
          {approval.decidedByUrn ? (
            <DetailRow label="Decided by">
              {requesterLabel(approval.decidedByUrn, members)}
              {approval.decidedVia ? ` via ${approval.decidedVia}` : ""}
            </DetailRow>
          ) : null}
          {approval.decisionNote ? (
            <DetailRow label="Note">{approval.decisionNote}</DetailRow>
          ) : null}
        </section>
        <section className="space-y-2">
          <Text variant="small" className="font-medium">
            Arguments
          </Text>
          {approval.contentWithheld ? (
            <section className="border-border border p-3">
              <Text small muted>
                The call's arguments are withheld in this session.
              </Text>
            </section>
          ) : (
            <>
              <ArgumentsCard args={approval.argumentsPreview} />
              <Text small muted>
                Long values are shortened. The retry must send exactly these
                arguments.
              </Text>
            </>
          )}
        </section>
        {canDecide ? (
          <section className="space-y-2">
            <Label htmlFor={noteID}>Note for the agent</Label>
            <TextArea
              id={noteID}
              value={note}
              onChange={setNote}
              rows={3}
              placeholder="Optional"
              className="resize-none text-sm"
            />
          </section>
        ) : null}
      </div>
      {canDecide ? (
        <SheetFooter className="grid grid-cols-2 gap-3">
          <Button
            variant="destructive-primary"
            disabled={mutation.isPending}
            onClick={() => decide("deny")}
          >
            <Button.LeftIcon>
              {pending === "deny" && <Spinner className="mr-0" />}
            </Button.LeftIcon>
            <Button.Text>Deny</Button.Text>
          </Button>
          <Button
            variant="primary"
            disabled={mutation.isPending}
            onClick={() => decide("approve")}
          >
            <Button.LeftIcon>
              {pending === "approve" && <Spinner className="mr-0" />}
            </Button.LeftIcon>
            <Button.Text>Approve once</Button.Text>
          </Button>
        </SheetFooter>
      ) : (
        <CannotDecide approval={approval} />
      )}
    </>
  );
}

const CANNOT_DECIDE: Record<string, string> = {
  own_request: "You asked for this call, so another approver must decide it.",
  not_approver: "Only the approvers this policy names can decide it.",
  content_withheld:
    "Sign in to the dashboard with a role that can read session content to decide it.",
};

/** Says why a pending request offers no buttons, instead of leaving the
 *  approver to guess. */
function CannotDecide({ approval }: { approval: RiskPolicyApproval }) {
  const reason = approval.cannotDecideReason
    ? CANNOT_DECIDE[approval.cannotDecideReason]
    : undefined;
  if (!reason) return null;
  return (
    <SheetFooter>
      <Text small muted>
        {reason}
      </Text>
    </SheetFooter>
  );
}

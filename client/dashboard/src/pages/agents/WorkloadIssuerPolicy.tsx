import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Dialog } from "@/components/ui/Dialog";
import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import { useUpdateWorkloadIssuerMutation } from "@gram/client/react-query/updateWorkloadIssuer.js";
import { invalidateAllWorkloadAgentSignIn } from "@gram/client/react-query/workloadAgentSignIn.js";
import { invalidateAllWorkloadIdentities } from "@gram/client/react-query/workloadIdentities.js";
import { useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import { toast } from "sonner";
import type { TokenReuseControl } from "./tokenReuse";

export function AssertionReuseField({
  checked,
  onChange,
  disabled = false,
  canEnable = true,
}: {
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  /** False when the setting may only be turned off. */
  canEnable?: boolean;
}): JSX.Element {
  const descriptionId = useId();
  return (
    <div className="space-y-2 text-sm">
      <label className="flex items-center gap-2">
        <input
          type="checkbox"
          checked={checked}
          disabled={disabled || (!checked && !canEnable)}
          onChange={(event) => onChange(event.target.checked)}
          aria-describedby={descriptionId}
        />
        Let a sign-in token be reused until it expires
      </label>
      <p id={descriptionId} className="text-muted-foreground">
        Off by default, so a token that carries a unique ID signs in once.
        Tokens without one are unaffected. Turn this on only for platforms that
        send the same token again, such as Kubernetes service account tokens.
        Every other check still applies. This changes sign-in for every agent
        this platform signs in as, not just this one.
      </p>
      {!canEnable && (
        <p className="text-muted-foreground">
          This platform never sends a token twice, so reuse can only be turned
          off.
        </p>
      )}
    </div>
  );
}

/**
 * Edits one issuer's token reuse. The draft lives in this component, so its
 * parent keys it by issuer id: a refreshed list can never carry a draft over
 * to another issuer while the dialog is open.
 */
export function WorkloadIssuerPolicyDialog({
  issuer,
  projectSlug,
  control,
  open,
  onOpenChange,
}: {
  issuer: WorkloadIssuer;
  /** The project the issuer was read from, so the update finds it there. */
  projectSlug: string;
  control: Exclude<TokenReuseControl, "none">;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}): JSX.Element {
  const queryClient = useQueryClient();
  const [allowAssertionReuse, setAllowAssertionReuse] = useState(
    issuer.allowAssertionReuse ?? false,
  );
  const update = useUpdateWorkloadIssuerMutation({
    onSuccess: async () => {
      await Promise.all([
        invalidateAllWorkloadIdentities(queryClient, { refetchType: "all" }),
        invalidateAllWorkloadAgentSignIn(queryClient, { refetchType: "all" }),
      ]);
      onOpenChange(false);
      toast.success("Token reuse updated");
    },
    onError: (error) => {
      toast.error(
        error instanceof Error ? error.message : "Could not update token reuse",
      );
    },
  });
  const name = issuer.name || issuer.issuer;

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (update.isPending) return;
        if (next) setAllowAssertionReuse(issuer.allowAssertionReuse ?? false);
        onOpenChange(next);
      }}
    >
      <Dialog.Content>
        <Dialog.Header>
          <Dialog.Title>Token reuse for {name}</Dialog.Title>
          <Dialog.Description>
            This applies to every agent {name} signs in as.
          </Dialog.Description>
        </Dialog.Header>
        <AssertionReuseField
          checked={allowAssertionReuse}
          onChange={setAllowAssertionReuse}
          disabled={update.isPending}
          canEnable={control === "full"}
        />
        <Dialog.Footer>
          <Button
            variant="secondary"
            disabled={update.isPending}
            onClick={() => onOpenChange(false)}
          >
            <Button.Text>Cancel</Button.Text>
          </Button>
          <Button
            disabled={update.isPending}
            onClick={() =>
              update.mutate({
                request: {
                  ...(projectSlug ? { gramProject: projectSlug } : {}),
                  updateWorkloadIssuerForm: {
                    id: issuer.id,
                    allowAssertionReuse,
                  },
                },
              })
            }
          >
            <Button.Text>{update.isPending ? "Saving…" : "Save"}</Button.Text>
          </Button>
        </Dialog.Footer>
      </Dialog.Content>
    </Dialog>
  );
}

/**
 * Marks a platform allowed to reuse sign-in tokens. Single-use is the default
 * and shows nothing, so only the exception draws the eye. The flag grants
 * permission; it does not record that a token was reused.
 */
export function AssertionReuseBadge({
  issuer,
}: {
  issuer: WorkloadIssuer | undefined;
}): JSX.Element | null {
  if (!issuer?.allowAssertionReuse) return null;
  return (
    <Badge size="sm" variant="neutral">
      Token reuse allowed
    </Badge>
  );
}

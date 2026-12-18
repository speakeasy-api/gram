import type { JSX } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useConfirmDialog } from "@/components/ConfirmDialog";
import { Button } from "@/components/ui/button";
import { useOnUnmount } from "@/hooks/useOnUnmount";
import {
  cancelOrganizationFetches,
  invalidateOrganizationActivity,
  invalidateOrganizationDetails,
  writeOrganizationToCache,
} from "@/lib/adminQueries";
import {
  errorMessage,
  setOrganizationEmailSuppression,
  type AdminOrganization,
} from "@/lib/gramAdminApi";

export function EmailSuppression({
  org,
}: {
  org: AdminOrganization;
}): JSX.Element {
  const qc = useQueryClient();
  const [confirm, dialog, cancel] = useConfirmDialog();
  useOnUnmount(cancel);
  const mutation = useMutation({
    mutationFn: setOrganizationEmailSuppression,
    onMutate: () => cancelOrganizationFetches(qc),
    onSuccess: (updated) => {
      writeOrganizationToCache(qc, updated);
      invalidateOrganizationDetails(qc, updated);
      invalidateOrganizationActivity(qc, updated.id);
    },
  });
  const manual = Boolean(org.non_marketing_email_suppressed_at);
  const automatic = org.non_marketing_email_automatically_suppressed;
  const label = manual ? "Clear manual suppression" : "Suppress routine email";

  async function change() {
    const accepted = await confirm({
      title: label,
      description: `Change manual routine nonmarketing email suppression for ${org.name} (${org.id}) from ${manual ? "on" : "off"} to ${manual ? "off" : "on"}. Clearing manual suppression never clears automatic trial suppression. Marketing consent is unchanged.`,
      confirmLabel: label,
    });
    if (accepted) mutation.mutate({ id: org.id, suppressed: !manual });
  }

  return (
    <div className="space-y-3">
      <dl className="space-y-2 text-sm">
        <div>
          <dt className="text-muted-foreground">Automatic trial suppression</dt>
          <dd>
            {automatic === undefined
              ? "Unavailable"
              : automatic
                ? "Active — demoted, unconverted trial"
                : "Inactive"}
          </dd>
        </div>
        <div>
          <dt className="text-muted-foreground">Manual suppression</dt>
          <dd>
            {automatic === undefined
              ? "Unavailable"
              : manual
                ? `Active since ${org.non_marketing_email_suppressed_at}`
                : "Inactive"}
          </dd>
        </div>
      </dl>
      <p className="text-muted-foreground text-sm">
        Routine nonmarketing email is suppressed when either setting is active.
        Clearing manual suppression does not change the trial or marketing
        consent.
      </p>
      <Button
        size="sm"
        variant="outline"
        disabled={mutation.isPending || automatic === undefined}
        onClick={() => void change()}
      >
        {mutation.isPending ? "Saving…" : label}
      </Button>
      {mutation.isError && (
        <p role="alert" className="text-destructive text-sm">
          {errorMessage(mutation.error)}
        </p>
      )}
      {mutation.isSuccess && (
        <p role="status" className="text-sm">
          Manual suppression updated.
        </p>
      )}
      {dialog}
    </div>
  );
}

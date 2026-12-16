import type { AdminInferenceKey } from "@gram/admin-client/models/components/admininferencekey";
import { inferenceKeysQuery, repairInferenceKey } from "@/lib/gramAdminClient";
import { useRef, type JSX, type ReactNode } from "react";
import { useForm } from "@tanstack/react-form";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useParams } from "@tanstack/react-router";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  inferenceSpendHistoryQuery,
  invalidateOrganizationBilling,
  organizationQuery,
  paygBillingSummaryQuery,
  stripeSubscriptionQuery,
} from "@/lib/adminQueries";
import {
  cancelStripeSubscription,
  errorMessage,
  GramAdminError,
  resumeStripeSubscription,
  setInferenceKeyMonthlyLimit,
  type AdminInferenceKeyType,
  type AdminInferenceSpendMonth,
  type AdminOrganization,
  type AdminPaygBillingSummary,
  type AdminStripeSubscription,
} from "@/lib/gramAdminApi";
import { useWriteReport } from "@/pages/organizations/writeReport";

import {
  billingState,
  formatBillingDate,
  formatExactUsd,
  formatRecordedThrough,
  formatTokenCount,
} from "./billingState";
import {
  RepairInferenceKey,
  type RepairKeySubmission,
} from "./RepairInferenceKey";
import { MeterUsage } from "./MeterUsage";
import { SpendBreakdown } from "./SpendBreakdown";

function Group({
  title,
  children,
}: {
  title: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <section className="mt-5 first:mt-0">
      <h5 className="text-muted-foreground mb-1 text-xs font-medium">
        {title}
      </h5>
      {children}
    </section>
  );
}

function Row({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="grid grid-cols-1 gap-1 py-1 sm:grid-cols-[12rem_minmax(0,1fr)] sm:items-baseline sm:gap-3">
      <span className="text-muted-foreground text-sm">{label}</span>
      <div className="min-w-0 text-sm">{children}</div>
    </div>
  );
}

function cycleLabel(start: string, end: string): string {
  const formattedStart = formatBillingDate(start);
  const formattedEnd = formatBillingDate(end);
  if (formattedStart === null || formattedEnd === null)
    return "Dates unavailable";
  return `${formattedStart} to ${formattedEnd}`;
}

function inferenceKeyPurpose(keyType: AdminInferenceKey["keyType"]): string {
  switch (keyType) {
    case "chat":
      return "Other inference";
    case "internal":
      return "Security and internal inference";
    default:
      return "Platform-managed inference";
  }
}

function inferenceKeyDisableCauseLabel(cause: string): string {
  switch (cause) {
    case "admin_lock":
      return "Admin lock";
    case "trial_demotion":
      return "Trial demotion";
    case "billing_inactive":
      return "Billing inactive";
    default:
      return cause;
  }
}

function inferenceKeyDisableCauses(key: AdminInferenceKey): string {
  if (!key.disableCausesClassified) return "Unclassified (legacy)";
  if (key.disableCauses == null || key.disableCauses.length === 0)
    return "No disable causes";

  return key.disableCauses.map(inferenceKeyDisableCauseLabel).join(", ");
}

function formatCredits(value: number): string {
  return new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits: 6,
  }).format(value);
}

const MIN_MONTHLY_LIMIT = 1;
const MAX_MONTHLY_LIMIT = 10_000;

function isWritableInferenceKey(
  key: AdminInferenceKey,
): key is AdminInferenceKey & { keyType: AdminInferenceKeyType } {
  return key.keyType === "chat" || key.keyType === "internal";
}

function InferenceKeyLimitEditor({
  organizationID,
  inferenceKey,
}: {
  organizationID: string;
  inferenceKey: AdminInferenceKey & { keyType: AdminInferenceKeyType };
}): JSX.Element {
  const qc = useQueryClient();
  const { announce, showFailure } = useWriteReport();
  const mutation = useMutation({
    mutationFn: (monthlyCredits: number) =>
      setInferenceKeyMonthlyLimit({
        organizationID,
        keyType: inferenceKey.keyType,
        monthlyCredits,
      }),
    onSuccess: async () => {
      showFailure(null);
      announce(`${inferenceKey.keyType} monthly limit updated.`);
      await qc.invalidateQueries({
        queryKey: inferenceKeysQuery(organizationID).queryKey,
      });
    },
    onError: (error) => {
      const message = `Could not update ${inferenceKey.keyType} monthly limit: ${errorMessage(error)}`;
      announce(message);
      showFailure(message);
    },
  });

  const inputID = `inference-key-limit-${inferenceKey.keyType}`;
  const errorID = `${inputID}-error`;

  const form = useForm({
    defaultValues: { monthlyCredits: String(inferenceKey.monthlyCredits) },
    onSubmit: async ({ value }) => {
      if (inferenceKey.disabled) return;
      showFailure(null);
      try {
        const updated = await mutation.mutateAsync(
          Number(value.monthlyCredits),
        );
        form.reset({ monthlyCredits: String(updated.monthly_credits) });
      } catch {
        // The mutation reports the failure through the page's shared live region.
      }
    },
  });

  return (
    <Row label="Monthly limit">
      <form
        className="flex max-w-sm items-start gap-2"
        onSubmit={(event) => {
          event.preventDefault();
          void form.handleSubmit();
        }}
      >
        <form.Field
          name="monthlyCredits"
          validators={{
            onChange: ({ value }) => {
              const parsed = Number(value);
              return value.trim() === "" ||
                !Number.isInteger(parsed) ||
                parsed < MIN_MONTHLY_LIMIT ||
                parsed > MAX_MONTHLY_LIMIT
                ? "Enter a whole-dollar limit from $1 to $10,000."
                : undefined;
            },
          }}
        >
          {(field) => {
            const invalid = !field.state.meta.isValid;
            const showValidation =
              !inferenceKey.disabled && field.state.meta.isDirty && invalid;
            return (
              <div className="flex-1">
                <label className="sr-only" htmlFor={inputID}>
                  {inferenceKey.keyType} monthly limit in USD
                </label>
                <Input
                  id={inputID}
                  type="number"
                  min={MIN_MONTHLY_LIMIT}
                  max={MAX_MONTHLY_LIMIT}
                  step={1}
                  name={field.name}
                  value={field.state.value}
                  disabled={inferenceKey.disabled || mutation.isPending}
                  aria-invalid={showValidation}
                  aria-describedby={showValidation ? errorID : undefined}
                  onBlur={field.handleBlur}
                  onChange={(event) => {
                    mutation.reset();
                    field.handleChange(event.target.value);
                  }}
                />
                {showValidation && (
                  <p id={errorID} className="text-destructive mt-1 text-xs">
                    {field.state.meta.errors[0]}
                  </p>
                )}
                {mutation.isError && (
                  <p role="alert" className="text-destructive mt-1 text-xs">
                    {errorMessage(mutation.error)}
                  </p>
                )}
                {inferenceKey.disabled && (
                  <p className="text-muted-foreground mt-1 text-xs">
                    Enable this key before changing its limit.
                  </p>
                )}
              </div>
            );
          }}
        </form.Field>
        <form.Subscribe
          selector={(state) =>
            [
              state.values.monthlyCredits,
              state.canSubmit,
              state.isSubmitting,
            ] as const
          }
        >
          {([value, canSubmit, isSubmitting]) => (
            <Button
              type="submit"
              size="sm"
              disabled={
                inferenceKey.disabled ||
                !canSubmit ||
                mutation.isPending ||
                isSubmitting ||
                Number(value) === inferenceKey.monthlyCredits
              }
            >
              {mutation.isPending || isSubmitting ? "Saving…" : "Save limit"}
            </Button>
          )}
        </form.Subscribe>
      </form>
    </Row>
  );
}

function InferenceKeyRepair({
  organizationID,
  inferenceKey,
  diagnosticsFresh,
}: {
  organizationID: string;
  inferenceKey: AdminInferenceKey & { keyType: AdminInferenceKeyType };
  diagnosticsFresh: boolean;
}): JSX.Element {
  const qc = useQueryClient();
  const { announce } = useWriteReport();
  const queryKey = inferenceKeysQuery(organizationID).queryKey;
  const mutation = useMutation({
    retry: false,
    mutationFn: (submission: RepairKeySubmission) =>
      repairInferenceKey({
        organizationId: organizationID,
        keyType: inferenceKey.keyType,
        ...submission,
      }),
    onSuccess: async (result) => {
      await qc.cancelQueries({ queryKey });
      qc.setQueryData<AdminInferenceKey[]>(queryKey, (current) =>
        current?.map((key) =>
          key.keyType === result.key.keyType
            ? { ...key, ...result.key, creditsUsed: key.creditsUsed }
            : key,
        ),
      );
      announce(
        `${inferenceKey.keyType} repair accepted; upstream reconciliation pending. Refresh diagnostics to verify application.`,
      );
      // A refresh failure is a read failure, never a failed write. Keep the accepted cache result.
      void qc
        .invalidateQueries({ queryKey }, { throwOnError: true })
        .catch(() => {
          announce(
            "Repair accepted; upstream reconciliation pending. Diagnostics refresh failed; reload to verify.",
          );
        });
    },
  });
  const causes = inferenceKey.disableCauses ?? [];
  const diagnostics = inferenceKey.causeDiagnostics ?? [];
  const metadataValid =
    diagnosticsFresh &&
    diagnostics.length === causes.length &&
    causes.every(
      (cause) =>
        diagnostics.filter(
          (item) => item.cause === cause && item.description.trim() !== "",
        ).length === 1,
    );
  return (
    <RepairInferenceKey
      keyType={inferenceKey.keyType}
      keyName={inferenceKeyPurpose(inferenceKey.keyType)}
      disabled={inferenceKey.disabled}
      classified={inferenceKey.disableCausesClassified}
      causes={causes.map((cause) => {
        const diagnostic = diagnostics.find((item) => item.cause === cause);
        return {
          cause,
          label: inferenceKeyDisableCauseLabel(cause),
          description: diagnostic?.description ?? "",
          removable: metadataValid && diagnostic?.removable === true,
          blockedReason: !metadataValid
            ? "Current lock diagnostics are unavailable. Refresh before repairing this key."
            : diagnostic?.blockedReason,
        };
      })}
      onSubmit={(submission) => mutation.mutateAsync(submission)}
    />
  );
}

function InferenceKeys({
  organizationID,
  keys,
  diagnosticsFresh,
}: {
  organizationID: string;
  keys: AdminInferenceKey[];
  diagnosticsFresh: boolean;
}): JSX.Element {
  return (
    <Group title="Platform-managed OpenRouter keys">
      {keys.length === 0 && (
        <p className="text-muted-foreground text-sm">
          No platform-managed keys have been materialized.
        </p>
      )}
      {keys.map((key) => (
        <div
          key={key.keyType}
          className="border-border mt-3 border-t pt-2 first:mt-0 first:border-0 first:pt-0"
        >
          <Row label="Key type">{key.keyType}</Row>
          <Row label="Purpose">{inferenceKeyPurpose(key.keyType)}</Row>
          <Row label="Current monthly usage">
            {formatCredits(key.creditsUsed)}
            {key.monthlyCredits === 0
              ? " (unlimited limit)"
              : ` of ${formatCredits(key.monthlyCredits)}`}
          </Row>
          <Row label="Configured monthly credit limit">
            {key.monthlyCredits === 0
              ? "Unlimited"
              : formatCredits(key.monthlyCredits)}
          </Row>
          <Row label="State">{key.disabled ? "Disabled" : "Enabled"}</Row>
          <Row label="Disable causes">{inferenceKeyDisableCauses(key)}</Row>
          {key.causeDiagnostics?.map((diagnostic) => (
            <p
              key={diagnostic.cause}
              className="mt-2 text-sm text-muted-foreground [overflow-wrap:anywhere]"
            >
              <span className="font-medium">
                {inferenceKeyDisableCauseLabel(diagnostic.cause)}:{" "}
              </span>
              {diagnostic.description}
              {diagnostic.blockedReason && (
                <span className="block text-xs">
                  {diagnostic.blockedReason}
                </span>
              )}
            </p>
          ))}
          {isWritableInferenceKey(key) && (
            <div className="my-3">
              <InferenceKeyRepair
                organizationID={organizationID}
                inferenceKey={key}
                diagnosticsFresh={diagnosticsFresh}
              />
            </div>
          )}
          {isWritableInferenceKey(key) && (
            <InferenceKeyLimitEditor
              organizationID={organizationID}
              inferenceKey={key}
            />
          )}
        </div>
      ))}
    </Group>
  );
}

function hasSufficientHistory(months: AdminInferenceSpendMonth[]): boolean {
  const previous = months.at(-2);
  const latest = months.at(-1);
  return previous !== undefined && previous.period_end === latest?.period_start;
}

function InferenceSpendHistory({
  months,
}: {
  months: AdminInferenceSpendMonth[];
}): JSX.Element {
  const showGraph = hasSufficientHistory(months);
  const amounts = months.map((month) => Number.parseFloat(month.spend_usd));
  const maximum = Math.max(0, ...amounts);

  return (
    <Group title="Monthly inference spend">
      {months.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          No complete monthly inference spend has been recorded yet.
        </p>
      ) : showGraph ? (
        <figure
          aria-label="Monthly inference spend graph"
          // One grid for every month, so the bars share a width and compare.
          className="grid grid-cols-[5rem_minmax(0,1fr)_auto] gap-x-3 gap-y-2 sm:grid-cols-[5rem_minmax(8rem,1fr)_7rem]"
        >
          <figcaption className="sr-only">
            Monthly inference spend by completed UTC calendar month
          </figcaption>
          {months.map((month, index) => {
            const amount = amounts[index] ?? 0;
            const width = maximum === 0 ? 0 : (amount / maximum) * 100;
            return (
              <div
                key={month.period_start}
                className="col-span-full grid grid-cols-subgrid items-center"
              >
                <span className="text-muted-foreground text-xs">
                  {formatBillingDate(month.period_start) ?? month.period_start}
                </span>
                <div
                  aria-hidden="true"
                  className="bg-muted h-3 overflow-hidden rounded-sm"
                >
                  <div
                    className="bg-primary h-full rounded-sm"
                    style={{ width: `${width}%` }}
                  />
                </div>
                <span className="text-right text-sm tabular-nums">
                  {formatExactUsd(month.spend_usd) ?? "—"}
                </span>
              </div>
            );
          })}
        </figure>
      ) : (
        months.map((month) => (
          <Row
            key={month.period_start}
            label={formatBillingDate(month.period_start) ?? month.period_start}
          >
            {formatExactUsd(month.spend_usd) ?? "—"}
          </Row>
        ))
      )}
      {months.length > 0 ? (
        <p className="text-muted-foreground mt-2 text-xs">
          Complete UTC calendar months only.
        </p>
      ) : null}
    </Group>
  );
}

function BillingSummary({
  summary,
}: {
  summary: AdminPaygBillingSummary;
}): JSX.Element {
  const recordedThrough = formatRecordedThrough(summary.recorded_through);
  return (
    <Group title="Current billing cycle">
      <Row label="Period">
        {cycleLabel(summary.period_start, summary.period_end)}
      </Row>
      <Row label="Tokens under management">
        {formatTokenCount(summary.tum_tokens) ?? "—"}
      </Row>
      <Row label="TUM unit price">
        {formatExactUsd(summary.tum_unit_price_usd) ?? "—"} per token
      </Row>
      <Row label="TUM cost">{formatExactUsd(summary.tum_cost_usd) ?? "—"}</Row>
      <Row label="Inference spend">
        {formatExactUsd(summary.other_inference_spend_usd) ?? "—"}
      </Row>
      {recordedThrough && (
        <Row label="Spend recorded through">{recordedThrough}</Row>
      )}
      <Row label="Estimated total">
        <strong>{formatExactUsd(summary.estimated_total_usd) ?? "—"}</strong>
      </Row>
      <p className="text-muted-foreground mt-2 text-xs">
        This is an estimate, not a bill. Inference spend includes completed UTC
        days only, and the invoice can finalize up to 72 hours after the cycle
        ends.
      </p>
    </Group>
  );
}

function paymentLabel(subscription: AdminStripeSubscription): string {
  if (subscription.payment_failed) return "Payment failed";
  if (subscription.status === "past_due") return "Past due";
  if (
    [
      "canceled",
      "unpaid",
      "incomplete",
      "incomplete_expired",
      "paused",
    ].includes(subscription.status)
  ) {
    return "Not collecting";
  }
  return "No payment failure reported";
}

function SubscriptionDetails({
  subscription,
}: {
  subscription: AdminStripeSubscription;
}): JSX.Element {
  const state = billingState(subscription);
  return (
    <Group title="Subscription and payment">
      {state.paymentFailed && (
        <p role="alert" className="text-destructive mb-2 text-sm font-medium">
          The latest invoice has an unpaid balance.
        </p>
      )}
      <Row label="Subscription status">
        {subscription.status.replaceAll("_", " ")}
      </Row>
      <Row label="Payment state">{paymentLabel(subscription)}</Row>
      <Row label="Current period">
        {cycleLabel(
          subscription.current_period_start,
          subscription.current_period_end,
        )}
      </Row>
      {subscription.trial_end && (
        <Row label="Trial ends">
          {formatBillingDate(subscription.trial_end) ?? "—"}
        </Row>
      )}
      {state.kind === "ending" && (
        <Row label="Scheduled cancellation">
          {formatBillingDate(state.date) ?? "At the end of the current period"}
        </Row>
      )}
      {subscription.canceled_at && (
        <Row label="Cancellation requested">
          {formatBillingDate(subscription.canceled_at) ?? "—"}
        </Row>
      )}
    </Group>
  );
}

export function BillingRoute(): JSX.Element | null {
  const { idOrSlug } = useParams({ from: "/organizations/$idOrSlug" });
  const { data } = useQuery(organizationQuery(idOrSlug));
  if (!data) return null;
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <SpendBreakdown key={`spend-${data.id}`} organizationID={data.id} />
      <MeterUsage key={`usage-${data.id}`} organizationID={data.id} />
      <Billing key={data.id} org={data} />
    </div>
  );
}

export function Billing({ org }: { org: AdminOrganization }): JSX.Element {
  const qc = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const { announce, showFailure } = useWriteReport();
  const control = useRef<HTMLButtonElement>(null);

  const inferenceKeysResult = useQuery(inferenceKeysQuery(org.id));
  const inferenceSpendHistoryResult = useQuery(
    inferenceSpendHistoryQuery(org.id),
  );
  const subscriptionQuery = useQuery(stripeSubscriptionQuery(org.id));
  const subscription = subscriptionQuery.data;
  const state = subscription ? billingState(subscription) : null;
  const showCurrentBillingCycle =
    subscription?.status === "active" || subscription?.status === "past_due";
  const summaryQuery = useQuery({
    ...paygBillingSummaryQuery(org.id),
    enabled: showCurrentBillingCycle,
  });

  const mutation = useMutation({
    mutationFn: (cancel: boolean) =>
      cancel
        ? cancelStripeSubscription(org.id)
        : resumeStripeSubscription(org.id),
    onSuccess: (updated) => {
      qc.setQueryData(stripeSubscriptionQuery(org.id).queryKey, updated);
      void invalidateOrganizationBilling(qc, org.id);
    },
  });

  const changeCancellation = async (cancel: boolean): Promise<void> => {
    const confirmed = await confirm({
      title: `${cancel ? "Cancel" : "Resume"} pay as you go for ${org.name}?`,
      description: cancel
        ? "Billing and service continue until the current period ends."
        : "The subscription will continue past the current period.",
      confirmLabel: cancel ? "Cancel pay as you go" : "Resume pay as you go",
      destructive: cancel,
    });
    if (!confirmed) {
      control.current?.focus();
      return;
    }

    showFailure(null);
    mutation.mutate(cancel, {
      onSuccess: () =>
        announce(
          `${org.name} pay as you go ${cancel ? "will end after this period" : "will continue"}.`,
        ),
      onError: (error) => {
        const text = `Could not update billing for ${org.name}: ${errorMessage(error)}`;
        announce(text);
        showFailure(text);
      },
      onSettled: () => {
        setTimeout(function restoreControlFocus() {
          const target = control.current;
          if (!target?.isConnected) return;
          if (target.disabled) {
            setTimeout(restoreControlFocus);
            return;
          }
          target.focus();
        });
      },
    });
  };

  const missingSubscription =
    subscriptionQuery.error instanceof GramAdminError &&
    subscriptionQuery.error.status === 404;

  return (
    <div className="border-border bg-muted/10 rounded-md border p-4">
      {subscriptionQuery.isPending && (
        <p className="text-muted-foreground text-sm">Loading billing…</p>
      )}
      {missingSubscription && (
        <p className="text-muted-foreground text-sm">
          This organization has no Stripe subscription.
        </p>
      )}
      {subscriptionQuery.isError && !missingSubscription && (
        <p role="alert" className="text-destructive text-sm">
          Could not load subscription: {errorMessage(subscriptionQuery.error)}
        </p>
      )}
      {subscription && <SubscriptionDetails subscription={subscription} />}

      {inferenceKeysResult.data && (
        <InferenceKeys
          organizationID={org.id}
          keys={inferenceKeysResult.data}
          diagnosticsFresh={
            !inferenceKeysResult.isError &&
            inferenceKeysResult.fetchStatus === "idle"
          }
        />
      )}
      {inferenceKeysResult.isPending && (
        <p className="text-muted-foreground mt-5 text-sm">
          Loading OpenRouter keys…
        </p>
      )}
      {inferenceKeysResult.isError && (
        <p role="alert" className="text-destructive mt-5 text-sm">
          Could not load OpenRouter keys:{" "}
          {errorMessage(inferenceKeysResult.error)}
        </p>
      )}

      {showCurrentBillingCycle && summaryQuery.data && (
        <BillingSummary summary={summaryQuery.data} />
      )}
      {showCurrentBillingCycle &&
        summaryQuery.isPending &&
        summaryQuery.fetchStatus !== "idle" && (
          <p className="text-muted-foreground mt-5 text-sm">
            Loading current billing cycle…
          </p>
        )}
      {showCurrentBillingCycle && summaryQuery.isError && (
        <p role="alert" className="text-destructive mt-5 text-sm">
          Could not load current billing cycle:{" "}
          {errorMessage(summaryQuery.error)}
        </p>
      )}

      {inferenceSpendHistoryResult.data ? (
        <InferenceSpendHistory months={inferenceSpendHistoryResult.data} />
      ) : null}
      {inferenceSpendHistoryResult.isPending ? (
        <p className="text-muted-foreground mt-5 text-sm">
          Loading inference spend history…
        </p>
      ) : null}
      {inferenceSpendHistoryResult.isError ? (
        <p role="alert" className="text-destructive mt-5 text-sm">
          Could not load inference spend history:{" "}
          {errorMessage(inferenceSpendHistoryResult.error)}
        </p>
      ) : null}

      {state &&
        (state.kind === "active" ||
          state.kind === "trialing" ||
          state.kind === "ending") && (
          <Group title="Controls">
            <Button
              ref={control}
              size="sm"
              variant={state.kind === "ending" ? "default" : "destructive"}
              disabled={mutation.isPending}
              onClick={() => void changeCancellation(state.kind !== "ending")}
            >
              {state.kind === "ending"
                ? "Resume pay as you go"
                : "Cancel pay as you go"}
            </Button>
          </Group>
        )}
      {confirmDialog}
    </div>
  );
}

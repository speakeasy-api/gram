import { EmailSuppression } from "@/pages/organization/EmailSuppression";
import { useRef, useState, type JSX, type Ref } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "@tanstack/react-router";
import { Circle, CircleAlert, CircleCheck, LoaderCircle } from "lucide-react";
import { toast } from "sonner";

import { useConfirmDialog } from "@/components/ConfirmDialog";
import { CopyValue } from "@/components/CopyValue";
import { ExternalLinkButton } from "@/components/ExternalLinkButton";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { AdoptionDashboardLink } from "@/pages/organization/AdoptionDashboardLink";
import { OnboardingPlaybook } from "@/pages/organization/OnboardingPlaybook";
import { TrialFacts, TrialSummary } from "@/pages/organization/TrialFacts";
import { OrganizationActions } from "@/pages/organizations/OrganizationActions";
import { canStartTrial } from "@/pages/organizations/rowActions";
import { SetStripeCustomer } from "@/pages/organization/SetStripeCustomer";
import { SetStripeSubscription } from "@/pages/organization/SetStripeSubscription";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { useOnUnmount } from "@/hooks/useOnUnmount";
import { ACCOUNT_TYPE_OPTIONS, isAccountType } from "@/lib/accountTypes";
import { creationSourceFact } from "@/lib/creationSource";
import {
  cancelOrganizationFetches,
  invalidateOrganizationActivity,
  invalidateOrganizationBilling,
  invalidateOrganizationDetails,
  invalidateOrganizations,
  invalidateOrganizationStats,
  organizationQuery,
  writeOrganizationToCache,
} from "@/lib/adminQueries";
import {
  cancelStripeSubscription,
  errorMessage,
  GramAdminError,
  markEnterpriseTrialConverted,
  updateOrganization,
  type AdminOrganization,
} from "@/lib/gramAdminApi";
import { cn, fmtDateShort } from "@/lib/utils";
import { useWriteReport } from "@/pages/organizations/writeReport";

function Row({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}) {
  return (
    <div className="grid grid-cols-1 gap-1 py-1 sm:grid-cols-[7.5rem_minmax(0,1fr)] sm:items-center sm:gap-3">
      <span data-slot="field-label" className="text-muted-foreground text-sm">
        {label}
      </span>
      <div>{children}</div>
    </div>
  );
}

function Panel({
  title,
  children,
  className,
  headingRef,
  meta,
}: {
  title: string;
  children: React.ReactNode;
  className?: string;
  headingRef?: Ref<HTMLHeadingElement>;
  meta?: React.ReactNode;
}) {
  return (
    <section className={cn("bg-card rounded-lg border", className)}>
      <div className="flex items-center justify-between gap-4 border-b px-5 py-2.5">
        {/* h5 follows the record name's h4 in RecordHeader. */}
        <h5
          ref={headingRef}
          tabIndex={headingRef ? -1 : undefined}
          className="text-sm font-semibold"
        >
          {title}
        </h5>
        {meta}
      </div>
      <div className="p-5">{children}</div>
    </section>
  );
}

function yesNo(v: boolean): string {
  return v ? "yes" : "no";
}

function canMarkEnterpriseTrialConverted(org: AdminOrganization): boolean {
  return (
    org.trial_tier === "enterprise" &&
    (org.trial_state === "running" ||
      org.trial_state === "ending_soon" ||
      org.trial_state === "expired" ||
      org.trial_state === "demoted") &&
    !org.trial_converted_at
  );
}

// Enterprise is billed by contract, not through the Stripe subscription PAYG
// uses. Moving an organization that still has one is two writes, the account
// type and then the cancellation, so it gets its own dialog that runs both and
// shows where each stands.
type MoveStep = "idle" | "running" | "done" | "failed";

type EnterpriseMove = {
  open: boolean;
  // The tier the organization left, for the announcement: the record reads
  // enterprise as soon as the first step lands.
  from: string;
  tier: MoveStep;
  stripe: MoveStep;
  error: string | null;
};

const NO_ENTERPRISE_MOVE: EnterpriseMove = {
  open: false,
  from: "",
  tier: "idle",
  stripe: "idle",
  error: null,
};

const MOVE_STEP_STATUS: Record<MoveStep, string> = {
  idle: "not started",
  running: "in progress",
  done: "done",
  failed: "failed",
};

function MoveStepRow({
  state,
  children,
}: {
  state: MoveStep;
  children: React.ReactNode;
}): JSX.Element {
  return (
    <li data-state={state} className="flex items-center gap-2">
      {state === "running" ? (
        <LoaderCircle aria-hidden="true" className="size-4 animate-spin" />
      ) : state === "done" ? (
        <CircleCheck aria-hidden="true" className="text-success size-4" />
      ) : state === "failed" ? (
        <CircleAlert aria-hidden="true" className="text-destructive size-4" />
      ) : (
        <Circle aria-hidden="true" className="text-muted-foreground size-4" />
      )}
      <span>{children}</span>
      <span className="sr-only">({MOVE_STEP_STATUS[state]})</span>
    </li>
  );
}

function conversionConfirmation(org: AdminOrganization): string {
  let description =
    "This action ends the enterprise trial and prevents automatic demotion. Use this action only after the enterprise contract is confirmed.";
  if (org.trial_state === "expired") {
    description =
      "The trial period has ended, but demotion is not complete. This action prevents demotion and keeps enterprise access.";
  } else if (org.trial_state === "demoted") {
    description =
      "This action records the enterprise contract and restores enterprise access. Model provider keys with an admin lock or billing restriction remain disabled.";
  }
  if (org.disabled_at) {
    description += " The organization remains disabled after conversion.";
  }
  return description;
}

function conversionSuccessDescription(org: AdminOrganization): string {
  const access = org.disabled_at
    ? "The organization remains disabled."
    : org.trial_state === "demoted"
      ? "Enterprise access was restored."
      : "Enterprise access remains active.";
  return `${access} Conversion details are available on the Activity page.`;
}

// The view reads the record from the same query the layout above it reads, so
// the two hold one answer per render. A file route renders through `<Outlet/>`
// and cannot be handed a prop.
export function OverviewRoute(): JSX.Element | null {
  const { idOrSlug } = useParams({ from: "/organizations/$idOrSlug" });
  const { data } = useQuery(organizationQuery(idOrSlug));
  if (!data) return null;
  // Keyed, so a write in flight and the dialog asking about it belong to the
  // record they were started on. `RecordLayout` keys this whole subtree the
  // same way, which is what actually enforces it today; this one holds if the
  // view is ever mounted somewhere that does not.
  return <Overview key={data.id} org={data} idOrSlug={idOrSlug} />;
}

// One field per write. The endpoint takes both as optional, and a type that
// allows both would let a write carry a field the operator never touched.
type FactChange =
  | { account_type: string }
  | { whitelisted: boolean }
  | { internal: boolean };

export function Overview({
  org,
  idOrSlug,
}: {
  org: AdminOrganization;
  idOrSlug?: string;
}): JSX.Element {
  const qc = useQueryClient();
  const [confirm, confirmDialog] = useConfirmDialog();
  const { announce, showFailure } = useWriteReport();
  const [conversionOpen, setConversionOpen] = useState(false);
  const [conversionUncertain, setConversionUncertain] = useState(false);
  const [conversionPending, setConversionPending] = useState(false);

  // Where the keyboard goes when the dialog closes. `useConfirmDialog` has no
  // `DialogTrigger`, so Radix's own restore drops focus on `document.body`.
  const accountTypeControl = useRef<HTMLButtonElement>(null);
  const whitelistedControl = useRef<HTMLButtonElement>(null);
  const internalControl = useRef<HTMLButtonElement>(null);
  // Absent on a record from a server that predates the label.
  const isInternal = org.internal ?? false;
  const detailsHeading = useRef<HTMLHeadingElement>(null);
  const conversionControl = useRef<HTMLButtonElement>(null);
  const conversionContext = useRef(org);
  const conversionFocusAfterClose = useRef<"opener" | "details">("opener");
  const mounted = useRef(true);
  useOnUnmount(() => {
    mounted.current = false;
  });

  const conversionMut = useMutation({
    mutationFn: () => markEnterpriseTrialConverted({ id: org.id }),
  });

  const refreshConversionTruth = async (): Promise<void> => {
    invalidateOrganizationActivity(qc, org.id);
    await invalidateOrganizations(qc);
    await qc.fetchQuery(organizationQuery(org.id));
  };

  const focusConversionTarget = (): boolean => {
    if (!mounted.current) return false;
    const target =
      conversionFocusAfterClose.current === "details"
        ? detailsHeading.current
        : conversionControl.current;
    if (!target?.isConnected) return false;
    target.focus();
    return true;
  };

  const restoreConversionFocus = (): void => {
    // Controlled dialogs can skip close-autofocus when Presence unmounts. This
    // second path runs after React disconnects the focused dialog control.
    setTimeout(() => {
      focusConversionTarget();
    });
  };

  const restoreConversionFocusFromDialog = (event: Event): void => {
    // When Radix does run close-autofocus, focus at the end of its Presence
    // lifecycle. A timer alone runs while FocusScope still traps the keyboard.
    if (focusConversionTarget()) event.preventDefault();
  };

  const closeConversion = (focus: "opener" | "details"): void => {
    conversionFocusAfterClose.current = focus;
    setConversionOpen(false);
    restoreConversionFocus();
  };

  const convert = async (): Promise<void> => {
    if (conversionPending) return;
    const successDescription = conversionSuccessDescription(
      conversionContext.current,
    );
    setConversionPending(true);
    showFailure(null);
    try {
      await conversionMut.mutateAsync();
      await refreshConversionTruth();
      if (!mounted.current) return;
      setConversionUncertain(false);
      closeConversion("details");
      toast.success("Trial marked as converted", {
        description: successDescription,
      });
    } catch (error) {
      // Goa payload validation, admin auth, lookup, and provider preparation
      // all fail before the conversion transaction commits. A 409 is excluded:
      // the server also uses it when converted_at is already committed but the
      // organization access snapshot is incompatible.
      const preCommit =
        error instanceof GramAdminError &&
        (error.status === 400 ||
          error.status === 401 ||
          error.status === 403 ||
          error.status === 404 ||
          error.status === 422);
      if (!mounted.current) return;
      if (preCommit) {
        const text = `Could not mark ${org.name} as converted: ${errorMessage(error)}`;
        announce(text);
        showFailure(text);
        closeConversion("opener");
        return;
      }

      const text = `Conversion may already be recorded. Refreshing canonical organization truth after: ${errorMessage(error)}`;
      setConversionUncertain(true);
      announce(text);
      showFailure(text);
      try {
        await refreshConversionTruth();
      } catch {
        // Retry remains available when canonical truth cannot be loaded.
      }
    } finally {
      if (mounted.current) setConversionPending(false);
    }
  };

  const mut = useMutation({
    mutationFn: (change: FactChange) =>
      updateOrganization({ id: org.id, ...change }),
    // Through `adminQueries`, like every other admin write. A copy of the cache
    // path spelled out here is how one of its caches gets left out: this one
    // cancelled nothing, so a list read already in flight put the pre-write row
    // back, and the stats kept their old totals.
    onMutate: () => cancelOrganizationFetches(qc),
    onSuccess: (updated) => {
      writeOrganizationToCache(qc, updated);
      invalidateOrganizationDetails(qc, updated);
    },
    // A failed write replaces nothing it cancelled, so the totals have to be
    // asked for again. The record needs nothing: it was never repainted.
    onError: () => invalidateOrganizationStats(qc),
  });

  const [move, setMove] = useState<EnterpriseMove>(NO_ENTERPRISE_MOVE);
  const moveRunning = move.tier === "running" || move.stripe === "running";
  const moveFinished = move.tier === "done" && move.stripe === "done";

  const cancelSubscriptionMut = useMutation({
    mutationFn: () => cancelStripeSubscription(org.id),
    onSuccess: () => invalidateOrganizationBilling(qc, org.id),
  });

  const closeMove = (): void => {
    setMove(NO_ENTERPRISE_MOVE);
    setTimeout(() => accountTypeControl.current?.focus());
  };

  // Runs whichever steps are not done yet, so Retry after a failed
  // cancellation does not write the account type a second time.
  const runEnterpriseMove = async (): Promise<void> => {
    if (moveRunning) return;
    showFailure(null);
    if (move.tier !== "done") {
      setMove((m) => ({ ...m, tier: "running", error: null }));
      try {
        await mut.mutateAsync({ account_type: "enterprise" });
      } catch (error) {
        if (!mounted.current) return;
        const text = `Could not update ${org.name}: ${errorMessage(error)}`;
        announce(text);
        setMove((m) => ({ ...m, tier: "failed", error: text }));
        return;
      }
      if (!mounted.current) return;
      announce(`${org.name} updated. Account type: ${move.from} → enterprise.`);
    }
    setMove((m) => ({ ...m, tier: "done", stripe: "running", error: null }));
    try {
      await cancelSubscriptionMut.mutateAsync();
    } catch (error) {
      if (!mounted.current) return;
      const text = `${org.name} is on enterprise, but its Stripe subscription was not cancelled and is still billing: ${errorMessage(error)}`;
      announce(text);
      setMove((m) => ({ ...m, stripe: "failed", error: text }));
      return;
    }
    if (!mounted.current) return;
    announce(
      `${org.name} Stripe subscription will end after the current billing period.`,
    );
    setMove((m) => ({ ...m, stripe: "done" }));
  };

  const commit = async (
    change: FactChange,
    // Old → new, in the operator's words. The dialog asks it and the
    // announcement reports it, so the two cannot name different changes.
    describe: string,
    control: React.RefObject<HTMLButtonElement | null>,
  ): Promise<void> => {
    const confirmed = await confirm({
      title: `Update ${org.name}?`,
      description: `${describe}.`,
      confirmLabel: "Save",
    });
    if (!confirmed) {
      // Nothing disables the control on this exit, so it takes the keyboard now.
      control.current?.focus();
      return;
    }

    // A new write does not run under the last one's failure.
    showFailure(null);
    mut.mutate(change, {
      onSuccess: () => announce(`${org.name} updated. ${describe}.`),
      onError: (error) => {
        const text = `Could not update ${org.name}: ${errorMessage(error)}`;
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

  const createdVia = creationSourceFact(org.creation_source);

  const showTrialPanel =
    org.trial_state === "running" ||
    org.trial_state === "ending_soon" ||
    org.trial_state === "expired" ||
    org.trial_state === "demoted" ||
    canStartTrial(org);

  return (
    <div
      data-slot="organization-overview"
      className="flex flex-wrap items-start gap-6"
    >
      <div
        data-slot="organization-overview-main"
        className="min-w-[min(100%,32rem)] flex-[2_1_32rem] space-y-8"
      >
        <Panel
          title="Details"
          headingRef={detailsHeading}
          meta={
            <span className="text-muted-foreground text-xs">
              Updated {fmtDateShort(org.updated_at)}
            </span>
          }
        >
          <Row label="Name">
            <span className="text-sm">{org.name}</span>
          </Row>
          <Row label="Slug">
            <CopyValue label="Slug" value={org.slug} className="text-sm" />
          </Row>
          <Row label="Organization ID">
            <CopyValue
              label="Organization ID"
              value={org.id}
              className="text-sm"
            />
          </Row>
          <Row label="Created via">
            <div className="flex flex-wrap items-center gap-2">
              <span
                className={cn(
                  "text-sm",
                  createdVia.recorded ? undefined : "text-muted-foreground",
                )}
              >
                {createdVia.label}
              </span>
              {createdVia.platformAdmin && (
                <span className="text-muted-foreground rounded-full border px-2 py-0.5 text-[0.6875rem] font-medium tracking-wide">
                  PROSPECT FLOW
                </span>
              )}
            </div>
          </Row>
          <Row label="WorkOS org ID">
            {org.workos_id ? (
              <span className="flex min-w-0 items-center gap-1">
                <CopyValue
                  label="WorkOS org ID"
                  value={org.workos_id}
                  className="text-sm"
                />
                {/* Absent when the deployment has no WorkOS environment set. */}
                {org.workos_dashboard_url ? (
                  <ExternalLinkButton
                    href={org.workos_dashboard_url}
                    label="Open in WorkOS"
                  />
                ) : null}
              </span>
            ) : (
              <span className="text-muted-foreground text-sm">-</span>
            )}
          </Row>
          <Row label="Stripe customer ID">
            <SetStripeCustomer
              key={org.id}
              org={org}
              focusFallbackRef={detailsHeading}
            />
          </Row>
          <Row label="Stripe subscription ID">
            <SetStripeSubscription
              key={org.id}
              org={org}
              focusFallbackRef={detailsHeading}
            />
          </Row>
          <Row label="Account type">
            <Select
              value={org.account_type}
              disabled={mut.isPending || conversionPending || moveRunning}
              onValueChange={(v) => {
                if (v === "enterprise" && org.stripe_subscription_id) {
                  setMove({
                    ...NO_ENTERPRISE_MOVE,
                    open: true,
                    from: org.account_type,
                  });
                  return;
                }
                void commit(
                  { account_type: v },
                  `Account type: ${org.account_type} → ${v}`,
                  accountTypeControl,
                );
              }}
            >
              <SelectTrigger
                ref={accountTypeControl}
                className="h-auto w-auto px-2 py-1.5"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {ACCOUNT_TYPE_OPTIONS.map((t) => (
                  <SelectItem key={t} value={t}>
                    {t}
                  </SelectItem>
                ))}
                {!isAccountType(org.account_type) && (
                  <SelectItem value={org.account_type}>
                    {org.account_type}
                  </SelectItem>
                )}
              </SelectContent>
            </Select>
          </Row>
          <Row label="Whitelisted">
            <div className="flex flex-wrap items-center gap-3">
              <Switch
                ref={whitelistedControl}
                aria-label="Whitelisted"
                checked={org.whitelisted}
                disabled={mut.isPending || conversionPending}
                onCheckedChange={(v) => {
                  void commit(
                    { whitelisted: v },
                    `Whitelisted: ${yesNo(org.whitelisted)} → ${yesNo(v)}`,
                    whitelistedControl,
                  );
                }}
              />
              <span className="text-muted-foreground text-sm">
                {org.whitelisted
                  ? "Platform access, no demo gate"
                  : "Demo gate applies; MCP servers are not served"}
              </span>
            </div>
          </Row>
          <Row label="Internal">
            <div className="flex flex-wrap items-center gap-3">
              <Switch
                ref={internalControl}
                aria-label="Internal"
                checked={isInternal}
                disabled={mut.isPending || conversionPending}
                onCheckedChange={(v) => {
                  void commit(
                    { internal: v },
                    `Internal: ${yesNo(isInternal)} → ${yesNo(v)}`,
                    internalControl,
                  );
                }}
              />
              <span className="text-muted-foreground text-sm">
                {isInternal
                  ? "Marked as employee-owned"
                  : "Not marked as employee-owned"}
              </span>
            </div>
          </Row>
          <Row label="Adoption Dashboard Link">
            <AdoptionDashboardLink key={org.id} org={org} />
          </Row>
          <TrialFacts org={org} />
        </Panel>

        <Panel title="Routine email suppression">
          <EmailSuppression key={org.id} org={org} />
        </Panel>
        <Panel title="Onboarding">
          <p className="text-muted-foreground text-sm">
            Configure the setup wizard cards this organization sees, including
            its playbook, step order, and stack context.
          </p>
          <OnboardingPlaybook organizationId={org.id} idOrSlug={idOrSlug} />
        </Panel>

        <Panel
          title="Danger zone"
          className="border-destructive [&_h5]:text-destructive"
        >
          <div className="flex flex-wrap items-center justify-between gap-4">
            <div className="min-w-0 flex-[1_1_12rem]">
              <p className="text-sm font-medium">
                {org.disabled_at
                  ? "Re-enable organization"
                  : "Disable organization"}
              </p>
              <p className="text-muted-foreground mt-0.5 text-sm">
                {org.disabled_at
                  ? `Disabled ${fmtDateShort(org.disabled_at)}. Re-enabling restores organization access for every member and takes effect at once. Pending work from the disabled period is canceled and trigger IDs are permanently retired. Canceled work is not replayed and triggers are not reactivated; automations require new trigger IDs. Model provider keys with admin, billing, or unknown disable causes remain disabled.`
                  : "Every member loses access to Speakeasy until the organization is re-enabled. Pending assistant work is canceled and trigger IDs are permanently retired. Re-enabling does not replay canceled work or reactivate triggers; automations require new trigger IDs. Work already in flight is not immediately terminated; data is retained."}
              </p>
            </div>
            <OrganizationActions
              org={org}
              layout="buttons"
              actions="lifecycle"
              focusFallbackRef={detailsHeading}
              buttonClassName={
                org.disabled_at
                  ? undefined
                  : "border-destructive bg-destructive text-white hover:bg-destructive/90 hover:text-white"
              }
            />
          </div>
          <div className="mt-4 flex flex-wrap items-center justify-between gap-4 border-t pt-4">
            <div className="min-w-0 flex-[1_1_12rem]">
              <p className="text-sm font-medium">Revoke API keys</p>
              <p className="text-muted-foreground mt-0.5 text-sm">
                Review and revoke this organization's live API keys. Revoked
                keys stop authenticating immediately.
              </p>
            </div>
            <Button variant="outline" size="sm" asChild>
              <Link
                to="/api-keys"
                search={{ scope: "organization", value: org.id }}
              >
                Review API keys
              </Link>
            </Button>
          </div>
        </Panel>
      </div>

      {showTrialPanel && (
        <aside
          data-slot="organization-overview-trial"
          className="bg-card w-full max-w-[21rem] flex-[1_1_18rem] rounded-lg border"
        >
          <div className="space-y-5 p-5">
            <TrialSummary org={org} />
            <div className="space-y-2">
              {canMarkEnterpriseTrialConverted(org) && (
                <Button
                  ref={conversionControl}
                  size="sm"
                  className="w-full"
                  disabled={conversionPending}
                  aria-label={`Mark ${org.name} as converted`}
                  onClick={() => {
                    conversionContext.current = org;
                    setConversionUncertain(false);
                    setConversionOpen(true);
                  }}
                >
                  Mark as converted
                </Button>
              )}
              <OrganizationActions
                org={org}
                layout="buttons"
                actions="trial"
                focusFallbackRef={detailsHeading}
                buttonClassName="h-8 w-full px-3 text-sm"
              />
            </div>
            {canMarkEnterpriseTrialConverted(org) && (
              <p className="text-muted-foreground text-xs">
                Converting keeps enterprise access and closes the trial.
              </p>
            )}
          </div>
        </aside>
      )}

      <Dialog
        open={conversionOpen}
        onOpenChange={(open) => {
          if (!open && !conversionPending) closeConversion("opener");
        }}
      >
        <DialogContent
          showCloseButton={!conversionPending}
          onCloseAutoFocus={restoreConversionFocusFromDialog}
        >
          <DialogHeader>
            <DialogTitle>Mark trial as converted?</DialogTitle>
            <DialogDescription>
              {conversionConfirmation(conversionContext.current)}
            </DialogDescription>
          </DialogHeader>
          {conversionUncertain && (
            <p role="alert" className="text-destructive text-sm">
              Conversion may already be recorded. A canonical organization
              refresh was requested. Retry safely uses the same idempotent
              operation.
            </p>
          )}
          <DialogFooter>
            <Button
              variant="ghost"
              size="sm"
              disabled={conversionPending}
              onClick={() => closeConversion("opener")}
            >
              Cancel
            </Button>
            <Button
              size="sm"
              disabled={conversionPending}
              aria-busy={conversionPending}
              onClick={() => void convert()}
            >
              {conversionPending ? (
                <>
                  <LoaderCircle
                    data-slot="conversion-spinner"
                    aria-hidden="true"
                    className="animate-spin"
                  />
                  Marking as converted…
                </>
              ) : conversionUncertain ? (
                "Retry"
              ) : (
                "Mark as converted"
              )}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={move.open}
        onOpenChange={(open) => {
          if (!open && !moveRunning) closeMove();
        }}
      >
        <DialogContent showCloseButton={!moveRunning}>
          <DialogHeader>
            <DialogTitle>Move {org.name} to enterprise?</DialogTitle>
            <DialogDescription>
              This changes the account type to enterprise, then sets the pay as
              you go Stripe subscription to cancel at the end of its current
              billing period. Stripe bills the customer for that period and
              nothing after it. From then on nothing charges them automatically:
              bill them under their contract, by invoice or a new contract
              subscription in Stripe.
            </DialogDescription>
          </DialogHeader>
          <ol data-slot="enterprise-move-steps" className="space-y-2 text-sm">
            <MoveStepRow state={move.tier}>
              Change the account type to enterprise
            </MoveStepRow>
            <MoveStepRow state={move.stripe}>
              Cancel the Stripe subscription
            </MoveStepRow>
          </ol>
          {!moveFinished && (
            <p className="text-muted-foreground text-sm">
              Stay on this page until both steps finish.
            </p>
          )}
          {move.error && (
            <p role="alert" className="text-destructive text-sm">
              {move.error}
            </p>
          )}
          <DialogFooter>
            {moveFinished ? (
              <Button size="sm" onClick={closeMove}>
                Done
              </Button>
            ) : (
              <>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={moveRunning}
                  onClick={closeMove}
                >
                  {move.tier === "done" ? "Close" : "Cancel"}
                </Button>
                <Button
                  size="sm"
                  disabled={moveRunning}
                  aria-busy={moveRunning}
                  onClick={() => void runEnterpriseMove()}
                >
                  {moveRunning
                    ? "Working…"
                    : move.error
                      ? "Retry"
                      : "Move to enterprise"}
                </Button>
              </>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {confirmDialog}
    </div>
  );
}

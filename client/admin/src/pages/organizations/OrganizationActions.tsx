import { CalendarIcon, MoreHorizontalIcon } from "lucide-react";
import {
  useContext,
  useSyncExternalStore,
  useId,
  useRef,
  useState,
  type FormEvent,
  type JSX,
  type ReactNode,
  type RefObject,
} from "react";
import { flushSync } from "react-dom";

import { Button } from "@/components/ui/button";
import { Calendar } from "@/components/ui/calendar";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import {
  errorMessage,
  MAX_TRIAL_REARM_DAYS,
  MAX_TRIAL_START_DAYS,
  MIN_TRIAL_REARM_DAYS,
  MIN_TRIAL_START_DAYS,
  type AdminOrganization,
} from "@/lib/gramAdminApi";
import {
  calendarDate,
  dayISO,
  dayOf,
  trialEndDay,
  utcTodayDay,
} from "@/lib/trialDates";
import { cn, fmtDateShort } from "@/lib/utils";

import {
  canExtendTrial,
  canRearmTrial,
  canStartTrial,
  useDisableOrganization,
  useEnableOrganization,
  useChangeTrialEndDate,
  useRearmTrial,
  useStartTrial,
} from "./rowActions";
import { WriteReportContext, type WriteReporter } from "./writeReport";

export type { WriteReporter } from "./writeReport";

// Restarted trials keep the same fourteen-day default as new trials.
const DEFAULT_TRIAL_DAYS = 14;

type DayBounds = { min: number; max: number };

const REARM_BOUNDS: DayBounds = {
  min: MIN_TRIAL_REARM_DAYS,
  max: MAX_TRIAL_REARM_DAYS,
};

const START_BOUNDS: DayBounds = {
  min: MIN_TRIAL_START_DAYS,
  max: MAX_TRIAL_START_DAYS,
};

function boundsHint({ min, max }: DayBounds): string {
  return `Enter a whole number of days between ${min} and ${max}.`;
}

type DayRange = {
  anchor: number;
  earliest: number;
  latest?: number;
  // Start counts from the UTC day of submit. Extend counts from the trial's
  // current end, which does not move if the dialog sits overnight.
  fromToday?: boolean;
};

// Trial dates are displayed in UTC. Tomorrow is the first future calendar day.
function trialDateRange(org: AdminOrganization): DayRange | undefined {
  const anchor = trialEndDay(org.trial_ends_at);
  if (anchor === undefined) return undefined;
  return {
    anchor,
    earliest: trialEndDay(new Date().toISOString())! + 1,
  };
}

function startTrialRange(): DayRange {
  const anchor = utcTodayDay();
  return {
    anchor,
    earliest: anchor + MIN_TRIAL_START_DAYS,
    latest: anchor + MAX_TRIAL_START_DAYS,
    fromToday: true,
  };
}

// UTC midnight is an external clock boundary, not state derived from a form.
function subscribeUtcDay(onChange: () => void): () => void {
  let timer: ReturnType<typeof setTimeout>;
  const schedule = (): void => {
    timer = setTimeout(
      () => {
        onChange();
        schedule();
      },
      Math.max(1, (utcTodayDay() + 1) * 86_400_000 - Date.now()),
    );
  };
  schedule();
  return () => clearTimeout(timer);
}

function liveRange(range: DayRange): DayRange {
  if (!range.fromToday)
    return { ...range, earliest: Math.max(range.earliest, utcTodayDay() + 1) };
  const anchor = utcTodayDay();
  if (anchor === range.anchor) return range;
  return {
    ...range,
    anchor,
    earliest: anchor + (range.earliest - range.anchor),
    latest:
      range.latest === undefined
        ? undefined
        : anchor + (range.latest - range.anchor),
  };
}

export function WriteReportProvider({
  value,
  children,
}: {
  value: WriteReporter;
  children: ReactNode;
}): JSX.Element {
  return (
    <WriteReportContext.Provider value={value}>
      {children}
    </WriteReportContext.Provider>
  );
}

type OpenDialog = "disable" | "extend" | "rearm" | "start";

/**
 * Disable, re-enable, extend, re-arm and start, wherever the record is on
 * screen: the row menu, the peek panel footer and the overview panels.
 *
 * One component for all of them, because they are the same actions against the
 * same record: two implementations would be two answers to "can this trial be
 * started" and two confirmations to keep in step.
 *
 * `buttons` names the shape rather than the place. It was `footer` while the
 * peek panel was the only surface that drew it that way.
 */
export function OrganizationActions({
  org,
  layout,
  actions = "all",
  buttonClassName,
  fieldTrigger,
  focusFallbackRef,
}: {
  org: AdminOrganization;
  layout: "menu" | "buttons";
  // Which of the organization's actions this instance draws. The overview
  // separates lifecycle actions into Danger zone and trial actions into the
  // Enterprise trial panel. `all` keeps the row menu and peek footer complete.
  actions?: "all" | "lifecycle" | "trial";
  // For a surface that is not the page's own background. A stock outline
  // button brings the page's border and fill with it, which inside a toned
  // panel reads as a control belonging to something else.
  buttonClassName?: string;
  // Compact control used where the trial field itself is the start action.
  fieldTrigger?: boolean;
  // A stable destination owned by the surface drawing these actions. Used when
  // a successful mutation replaces the disconnected control that opened the
  // dialog. Menu triggers remain their own stable destination.
  focusFallbackRef?: RefObject<HTMLElement | null>;
}): JSX.Element {
  const { announce, showFailure } = useContext(WriteReportContext);
  const [open, setOpen] = useState<OpenDialog>();

  // Held here rather than in the dialogs. A dialog unmounts as it closes, and
  // the write it started has to keep its cache update and its announcement.
  const disable = useDisableOrganization();
  const enable = useEnableOrganization();
  const extend = useChangeTrialEndDate();
  const rearm = useRearmTrial();
  const start = useStartTrial();

  const isDisabled = Boolean(org.disabled_at);
  const busy =
    disable.isPending ||
    enable.isPending ||
    extend.isPending ||
    rearm.isPending ||
    start.isPending;

  // The two failures a trial dialog reports, written once so the bounds refusal
  // and the server's own refusal are led by the same words.
  const extendFailureLead = `Could not change the trial end date for ${org.name}`;
  const rearmFailureLead = `Could not re-arm the trial for ${org.name}`;
  const startCopy = startTrialCopy(org);
  const startFailureLead = startCopy.failureLead;

  // Changing the end date uses a calendar. Re-arm counts from now, so it gets
  // no calendar and its dialog falls back to a day count.
  const extendRange = trialDateRange(org);
  const startRange = startTrialRange();

  // Read once and used by both layouts, so a menu caller cannot get a
  // different answer from a buttons caller passing the same `actions`.
  const showLifecycle = actions !== "trial";
  const showExtend =
    actions !== "lifecycle" && canExtendTrial(org) && extendRange !== undefined;
  const showStart = actions !== "lifecycle" && canStartTrial(org);
  const showRearm = actions !== "lifecycle" && canRearmTrial(org);

  const menuTrigger = useRef<HTMLButtonElement>(null);

  // Where the keyboard goes when a dialog closes. Radix restores focus to a
  // `DialogTrigger`, and these dialogs have none: its `onCloseAutoFocus`
  // cancels FocusScope's own restore and then focuses `triggerRef.current`,
  // which is null here, so without this every close drops the keyboard onto
  // `document.body`. The close handler also schedules an app-owned restore,
  // because browser smoke proved controlled unmount can skip that Radix hook.
  const openedFrom = useRef<HTMLElement | null>(null);

  const openDialog = (dialog: OpenDialog, from: HTMLElement | null): void => {
    openedFrom.current = from;
    // A failure the operator cancelled out of is not one the next attempt
    // should open holding.
    disable.reset();
    extend.reset();
    rearm.reset();
    start.reset();
    setOpen(dialog);
  };

  const focusOrigin = (control: HTMLElement | null): boolean => {
    if (control?.isConnected) {
      control.focus();
      return true;
    }

    const fallback = focusFallbackRef?.current;
    if (!fallback?.isConnected) return false;
    fallback.focus();
    return true;
  };

  const restoreAfterCommit = (control: HTMLElement | null): void => {
    // The controlled dialog can unmount without Radix firing close-autofocus in
    // a browser. Restore after React disconnects the dialog control instead of
    // relying on DialogTrigger behavior these dialogs do not have.
    setTimeout(() => {
      focusOrigin(control);
    });
  };

  const closeAfterWrite = (): void => {
    const control = openedFrom.current;
    setOpen(undefined);
    restoreAfterCommit(control);
  };

  const cancelDialog = (): void => {
    const control = openedFrom.current;
    // Cancellation leaves the opener in place. Commit the dialog removal now,
    // then restore focus before the event can expose document.body as a stop.
    flushSync(() => setOpen(undefined));
    focusOrigin(control);
  };

  const restoreFocus = (event: Event): void => {
    if (focusOrigin(openedFrom.current)) event.preventDefault();
  };

  const runDisable = (): void => {
    disable.mutate(org.id, {
      onSuccess: () => {
        closeAfterWrite();
        showFailure(null);
        announce(`${org.name} is disabled.`);
      },
      // The dialog stays open and carries the same failure, because that is
      // where the operator is looking.
      onError: (error) =>
        announce(`Could not disable ${org.name}: ${errorMessage(error)}`),
    });
  };

  const runEnable = (from: HTMLElement | null): void => {
    enable.mutate(org.id, {
      onSuccess: () => {
        showFailure(null);
        announce(`${org.name} is enabled.`);
        // The keyed Re-enable control is replaced by Disable when the canonical
        // record lands. Restore to it if it survived, or to the surface-owned
        // stable destination after React commits the replacement.
        restoreAfterCommit(from);
      },
      // The one write with no dialog, so its failure is shown as well as
      // spoken. Without the banner the only account of it on the page is
      // inside a region no sighted operator reads.
      onError: (error) => {
        const text = `Could not re-enable ${org.name}: ${errorMessage(error)}`;
        announce(text);
        showFailure(text);
      },
    });
  };

  const runExtend = (day: number): void => {
    extend.mutate(
      { id: org.id, endsAt: new Date(dayISO(day)) },
      {
        onSuccess: () => {
          closeAfterWrite();
          showFailure(null);
          announce(
            `${org.name} trial end date changed to ${fmtDateShort(dayISO(day))}.`,
          );
        },
        onError: (error) =>
          announce(`${extendFailureLead}: ${errorMessage(error)}`),
      },
    );
  };

  const runRearm = (days: number): void => {
    rearm.mutate(
      { id: org.id, days },
      {
        onSuccess: () => {
          closeAfterWrite();
          showFailure(null);
          announce(`${org.name} trial re-armed for ${dayCount(days)}.`);
        },
        onError: (error) =>
          announce(`${rearmFailureLead}: ${errorMessage(error)}`),
      },
    );
  };

  const runStart = (days: number): void => {
    start.mutate(
      { id: org.id, days },
      {
        onSuccess: () => {
          closeAfterWrite();
          showFailure(null);
          announce(startCopy.started(days));
        },
        onError: (error) =>
          announce(`${startFailureLead}: ${errorMessage(error)}`),
      },
    );
  };

  const dialogs = (
    <>
      {open === "disable" && (
        <ConfirmDisable
          org={org}
          pending={disable.isPending}
          failure={disable.error}
          onCancel={cancelDialog}
          onCloseAutoFocus={restoreFocus}
          onConfirm={runDisable}
        />
      )}
      {open === "extend" && (
        <TrialDaysDialog
          range={extendRange}
          title={`Change end date for ${org.name}?`}
          description={
            extendRange
              ? `The trial ends on ${fmtDateShort(org.trial_ends_at)} now.`
              : "Pick a future date (UTC)."
          }
          submitLabel="Save"
          pendingLabel="Saving..."
          failureLead={extendFailureLead}
          pending={extend.isPending}
          failure={extend.error}
          onCancel={cancelDialog}
          onCloseAutoFocus={restoreFocus}
          onSubmit={runExtend}
        />
      )}
      {open === "rearm" && (
        <TrialDaysDialog
          bounds={REARM_BOUNDS}
          range={undefined}
          title={`Re-arm the trial for ${org.name}?`}
          // Everything the write does, because an operator who reads "days" and
          // expects only a new date has been told less than half of it. The
          // gate is what the whitelist flag is called outside the schema.
          description="Restores the account type, removes the trial disable cause from model provider keys, and takes the organization out from behind the book-a-demo gate. Keys with admin, billing, or unknown causes remain disabled. The trial then runs for the days below, counted from now rather than from the date the old one ended."
          submitLabel="Re-arm"
          pendingLabel="Re-arming..."
          failureLead={rearmFailureLead}
          pending={rearm.isPending}
          failure={rearm.error}
          onCancel={cancelDialog}
          onCloseAutoFocus={restoreFocus}
          onSubmit={runRearm}
        />
      )}
      {open === "start" && (
        <TrialDaysDialog
          bounds={START_BOUNDS}
          range={startRange}
          title={startCopy.title}
          description="Puts the organization on the enterprise tier for the duration of the trial, brings the model provider keys up, and takes it out from behind the book-a-demo gate. The trial then runs until the date below, counted from today."
          submitLabel={startCopy.submitLabel}
          pendingLabel={startCopy.pendingLabel}
          failureLead={startFailureLead}
          pending={start.isPending}
          failure={start.error}
          onCancel={cancelDialog}
          onCloseAutoFocus={restoreFocus}
          onSubmit={runStart}
        />
      )}
    </>
  );

  // Everything this component draws is inside a table row that opens the
  // organization when it is clicked, and a portal's events travel up the React
  // tree rather than the DOM: a menu item, a dialog body and the dialog's own
  // backdrop all reach that handler from a portal at the end of the document.
  // None of them is a click on the row. `contents` keeps the box itself out of
  // both layouts.
  const contain = (children: ReactNode): JSX.Element => (
    <div className="contents" onClick={(event) => event.stopPropagation()}>
      {children}
    </div>
  );

  if (layout === "buttons") {
    return contain(
      <>
        {/* Named for the record, the same way the row menu trigger is. The
            panel's own name is the constant "Organization peek" and it swaps
            records under itself, so a bare "Disable" reaches a screen reader
            with nothing saying which organization it acts on.

            Live while a write is in flight, and marked busy instead. Disabling
            the control the operator just pressed drops the keyboard onto the
            body, and re-enabling is idempotent, so a second press costs a
            request and nothing else. */}
        {showLifecycle &&
          (isDisabled ? (
            <Button
              key="re-enable"
              variant="outline"
              size="xs"
              aria-label={`Re-enable ${org.name}`}
              aria-busy={busy}
              className={buttonClassName}
              onClick={(event) => runEnable(event.currentTarget)}
            >
              Re-enable
            </Button>
          ) : (
            <Button
              key="disable"
              variant="outline"
              size="xs"
              aria-label={`Disable ${org.name}`}
              aria-busy={busy}
              className={buttonClassName}
              onClick={(event) => openDialog("disable", event.currentTarget)}
            >
              Disable
            </Button>
          ))}
        {showExtend && (
          <Button
            variant="outline"
            size="xs"
            aria-label={`Change end date for ${org.name}`}
            aria-busy={busy}
            className={buttonClassName}
            onClick={(event) => openDialog("extend", event.currentTarget)}
          >
            Change end date
          </Button>
        )}
        {showRearm && (
          <Button
            variant="outline"
            size="xs"
            aria-label={`Re-arm trial for ${org.name}`}
            aria-busy={busy}
            className={buttonClassName}
            onClick={(event) => openDialog("rearm", event.currentTarget)}
          >
            Re-arm trial
          </Button>
        )}
        {showStart && (
          <Button
            variant="outline"
            size="xs"
            aria-label={startCopy.ariaLabel}
            aria-busy={busy}
            className={cn(
              fieldTrigger && FIELD_TRIGGER_CLASS_NAME,
              buttonClassName,
            )}
            onClick={(event) => openDialog("start", event.currentTarget)}
          >
            {fieldTrigger ? startCopy.fieldLabel : startCopy.actionLabel}
          </Button>
        )}
        {dialogs}
      </>,
    );
  }

  return contain(
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          {/* Named for the record, because a table full of identical "Actions"
              buttons tells a screen reader nothing about which row it is on. */}
          <Button
            ref={menuTrigger}
            variant="ghost"
            size="icon-xs"
            aria-label={`Actions for ${org.name}`}
            aria-busy={busy}
          >
            <MoreHorizontalIcon />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start">
          {showLifecycle &&
            (isDisabled ? (
              <DropdownMenuItem onSelect={() => runEnable(null)}>
                Re-enable
              </DropdownMenuItem>
            ) : (
              <DropdownMenuItem
                variant="destructive"
                // Opens the confirmation. The write waits for it: disabling
                // cuts a customer off, and this menu sits one row away from
                // four others.
                //
                // The trigger, not the item this fires on: the menu closes
                // with the dialog opening and takes the item down with it, and
                // the dialog has to give the keyboard back to something still
                // on the page.
                onSelect={() => openDialog("disable", menuTrigger.current)}
              >
                Disable
              </DropdownMenuItem>
            ))}
          {showExtend && (
            <DropdownMenuItem
              onSelect={() => openDialog("extend", menuTrigger.current)}
            >
              Change end date
            </DropdownMenuItem>
          )}
          {showRearm && (
            <DropdownMenuItem
              onSelect={() => openDialog("rearm", menuTrigger.current)}
            >
              Re-arm trial
            </DropdownMenuItem>
          )}
          {showStart && (
            <DropdownMenuItem
              onSelect={() => openDialog("start", menuTrigger.current)}
            >
              {startCopy.actionLabel}
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      {dialogs}
    </>,
  );
}

function dayCount(days: number): string {
  return `${days} ${days === 1 ? "day" : "days"}`;
}

// Account type's compact trigger: `h-auto w-auto px-2 py-1.5` on SelectTrigger.
// The start control in that row has to read as the same kind of field.
const FIELD_TRIGGER_CLASS_NAME =
  "h-auto w-auto min-w-0 px-2 py-1.5 text-left text-sm font-normal";

type StartTrialCopy = {
  actionLabel: string;
  fieldLabel: string;
  ariaLabel: string;
  title: string;
  submitLabel: string;
  pendingLabel: string;
  failureLead: string;
  started: (days: number) => string;
};

function startTrialCopy(org: AdminOrganization): StartTrialCopy {
  if (org.trial_state === "expired") {
    return {
      actionLabel: "Restart trial",
      fieldLabel: "Restart trial",
      ariaLabel: `Restart trial for ${org.name}`,
      title: `Restart the trial for ${org.name}?`,
      submitLabel: "Restart trial",
      pendingLabel: "Restarting...",
      failureLead: `Could not restart the trial for ${org.name}`,
      started: (days) => `${org.name} trial restarted for ${dayCount(days)}.`,
    };
  }

  return {
    actionLabel: "Start trial",
    fieldLabel: "No trial",
    ariaLabel: `Start trial for ${org.name}`,
    title: `Start a trial for ${org.name}?`,
    submitLabel: "Start trial",
    pendingLabel: "Starting...",
    failureLead: `Could not start the trial for ${org.name}`,
    started: (days) => `${org.name} trial started for ${dayCount(days)}.`,
  };
}

// The dialog's own account of a failure, beside the field it is about. The
// page's region does survive an open modal, because `hideOthers` exempts a node
// that carries `aria-live` by name, but it is sr-only and polite: on its own it
// leaves a sighted operator reading a dialog that reports nothing.
function Failure({
  id,
  children,
}: {
  id?: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <p id={id} role="alert" className="text-destructive text-sm">
      {children}
    </p>
  );
}

function ConfirmDisable({
  org,
  pending,
  failure,
  onCancel,
  onCloseAutoFocus,
  onConfirm,
}: {
  org: AdminOrganization;
  pending: boolean;
  failure: Error | null;
  onCancel: () => void;
  onCloseAutoFocus: (event: Event) => void;
  onConfirm: () => void;
}): JSX.Element {
  return (
    <Dialog
      open
      onOpenChange={(next) => {
        // Not while the write is in flight: the answer decides what the row
        // says next, and dismissing the dialog would leave the operator with
        // no account of how it ended.
        if (!next && !pending) onCancel();
      }}
    >
      <DialogContent onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader>
          <DialogTitle>Disable {org.name}?</DialogTitle>
          <DialogDescription>
            Every member loses access to Speakeasy until the organization is
            re-enabled. Pending assistant work is canceled and trigger IDs are
            permanently retired. Re-enabling does not replay canceled work or
            reactivate triggers; automations require new trigger IDs. Work
            already in flight is not immediately terminated.
          </DialogDescription>
        </DialogHeader>
        {failure && <Failure>{errorMessage(failure)}</Failure>}
        <DialogFooter>
          <Button
            variant="ghost"
            size="sm"
            disabled={pending}
            onClick={onCancel}
          >
            Cancel
          </Button>
          <Button
            variant="destructive"
            size="sm"
            disabled={pending}
            onClick={onConfirm}
          >
            {pending ? "Disabling..." : "Disable"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// One day-count dialog for both trial writes. Extend and re-arm ask the same
// question of the operator, refuse the same values and report a failure the
// same way; only their bounds and their words differ. Two copies would be two
// places to keep the refusal path honest.
//
// Exported for a test that renders it on a bounds pair neither endpoint uses.
// Both real pairs hold 1 and 365, so nothing else can tell a dialog that reads
// the `bounds` prop from one that hardcodes the extension bounds.
export function TrialDaysDialog({
  bounds = REARM_BOUNDS,
  range,
  title,
  description,
  submitLabel,
  pendingLabel,
  failureLead,
  pending,
  failure,
  onCancel,
  onCloseAutoFocus,
  onSubmit,
}: {
  bounds?: DayBounds;
  // A calendar sets the absolute end date; without it, re-arm takes a day count.
  range: DayRange | undefined;
  title: string;
  description: string;
  submitLabel: string;
  pendingLabel: string;
  failureLead: string;
  pending: boolean;
  failure: Error | null;
  onCancel: () => void;
  onCloseAutoFocus: (event: Event) => void;
  onSubmit: (days: number) => void;
}): JSX.Element {
  const { announce } = useContext(WriteReportContext);
  useSyncExternalStore(subscribeUtcDay, utcTodayDay);
  const [days, setDays] = useState(String(DEFAULT_TRIAL_DAYS));
  const [endsOn, setEndsOn] = useState<Date | undefined>(
    () =>
      range &&
      calendarDate(range.anchor + (range.fromToday ? DEFAULT_TRIAL_DAYS : 0)),
  );
  const [calendarOpen, setCalendarOpen] = useState(false);
  const [rejected, setRejected] = useState(false);
  const fieldID = useId();
  const messageID = useId();

  // Start counts from UTC today at submit. Recompute here and again in
  // submit: a dialog that sits across midnight must not keep the open-time
  // anchor, and submit must not use a render that happened before the day
  // rolled.
  const activeRange = range ? liveRange(range) : undefined;

  const hint = activeRange
    ? activeRange.fromToday
      ? `Pick a date between ${fmtDateShort(dayISO(activeRange.earliest))} and ${fmtDateShort(dayISO(activeRange.latest!))}.`
      : "Pick a future date (UTC)."
    : boundsHint(bounds);

  // What the picked date is worth as the request the server takes. NaN where
  // nothing is picked, so the guard below refuses it rather than sending it.
  const picked =
    endsOn && activeRange
      ? dayOf(endsOn) - (activeRange.fromToday ? activeRange.anchor : 0)
      : Number.NaN;

  const submit = (event: FormEvent): void => {
    event.preventDefault();
    // A disabled day is not an enforced value: the calendar can still be left
    // holding nothing, and the day count has no calendar at all.
    const currentRange = range ? liveRange(range) : undefined;
    const parsed = currentRange
      ? endsOn
        ? dayOf(endsOn) - (currentRange.fromToday ? currentRange.anchor : 0)
        : Number.NaN
      : Number(days);
    // The endpoint's own bounds, refused here so a request that cannot succeed
    // never leaves the browser. A whole number, because the interval the
    // server works in is a count of days.
    if (
      !Number.isInteger(parsed) ||
      (range && !range.fromToday
        ? parsed <
          Math.max(range.earliest, trialEndDay(new Date().toISOString())! + 1)
        : parsed < bounds.min || parsed > bounds.max)
    ) {
      setRejected(true);
      // Spoken as well as shown, because showing it a second time shows
      // nothing: the state and the text are both unchanged, so the same press
      // repeated leaves the DOM untouched and a `role="alert"` announces only
      // what is inserted or changed. The live region alternates a zero-width
      // space, so it speaks every time.
      announce(`${failureLead}: ${hint}`);
      return;
    }
    setRejected(false);
    onSubmit(parsed);
  };

  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (!next && !pending) onCancel();
      }}
    >
      <DialogContent onCloseAutoFocus={onCloseAutoFocus}>
        {/* noValidate, so a day count outside the bounds is refused in one
            place and reported in one voice. The browser's own bubble says
            something different in every browser, disappears on the next key
            and is not part of the accessibility tree. */}
        <form noValidate onSubmit={submit}>
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            {/* Radix points the dialog's description at this, so the bounds
                are announced with the title rather than only after a refusal. */}
            <DialogDescription>
              {description} {hint}
            </DialogDescription>
          </DialogHeader>

          <div className="my-4 flex items-center gap-2">
            <label htmlFor={fieldID} className="text-sm">
              {activeRange ? "Ends on" : "Days"}
            </label>
            {activeRange ? (
              <Popover open={calendarOpen} onOpenChange={setCalendarOpen}>
                <PopoverTrigger asChild>
                  <Button
                    id={fieldID}
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={pending}
                    aria-invalid={rejected}
                    aria-describedby={
                      rejected || failure ? messageID : undefined
                    }
                  >
                    <CalendarIcon />
                    {endsOn
                      ? fmtDateShort(dayISO(dayOf(endsOn)))
                      : "Pick a date"}
                  </Button>
                </PopoverTrigger>
                <PopoverContent align="start" className="w-auto p-0">
                  {/* Past UTC dates cannot be selected. */}
                  <Calendar
                    mode="single"
                    autoFocus
                    selected={endsOn}
                    defaultMonth={endsOn}
                    startMonth={calendarDate(activeRange.earliest)}
                    endMonth={
                      activeRange.latest === undefined
                        ? undefined
                        : calendarDate(activeRange.latest)
                    }
                    disabled={{
                      before: calendarDate(activeRange.earliest),
                      after:
                        activeRange.latest === undefined
                          ? undefined
                          : calendarDate(activeRange.latest),
                    }}
                    onSelect={(date) => {
                      setEndsOn(date);
                      setCalendarOpen(false);
                    }}
                  />
                </PopoverContent>
              </Popover>
            ) : (
              <Input
                id={fieldID}
                type="number"
                min={bounds.min}
                max={bounds.max}
                step={1}
                value={days}
                disabled={pending}
                aria-invalid={rejected}
                // Pointed at whichever message is under the field. Without it a
                // user who tabs back to the input is told it is invalid and not
                // what would make it valid: the bounds are in the dialog
                // description and in the alert, and neither is the field's.
                aria-describedby={rejected || failure ? messageID : undefined}
                onChange={(event) => setDays(event.target.value)}
                className="w-24"
              />
            )}
          </div>

          {/* The operator picks a date and the request sends a count, so the
              dialog says the date that count reaches. */}
          {activeRange && endsOn && (
            <p className="text-muted-foreground text-sm">
              The trial will end on {fmtDateShort(dayISO(dayOf(endsOn)))} (UTC).
              {activeRange.fromToday && ` ${dayCount(picked)} from today.`}
            </p>
          )}

          {/* One at a time. The bounds refusal is the newer of the two and it
              is about the value now in the field, so a stale server failure
              underneath it would give the operator two reasons and no way to
              tell which one the next press answers. */}
          {rejected && <Failure id={messageID}>{hint}</Failure>}
          {!rejected && failure && (
            <Failure id={messageID}>{errorMessage(failure)}</Failure>
          )}

          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={pending}
              onClick={onCancel}
            >
              Cancel
            </Button>
            <Button type="submit" size="sm" disabled={pending}>
              {pending ? pendingLabel : submitLabel}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import {
  AlertTriangleIcon,
  ArrowRightIcon,
  CheckIcon,
  LockIcon,
  PlusIcon,
  XIcon,
} from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { cn } from "@/lib/utils";
import {
  hostCount,
  indexRedirectClients,
  MAX_REDIRECT_HOSTS,
  parseRedirectHost,
  redirectImpact,
  sortedHosts,
  type RedirectClient,
} from "./redirectHosts";

const registrationSources: Record<string, { label: string; title: string }> = {
  dcr: { label: "DCR", title: "Dynamic client registration" },
  cimd: { label: "CIMD", title: "Client ID metadata document" },
  manual: { label: "Manual", title: "Manually registered" },
  registered: { label: "Registered", title: "Registration method unavailable" },
};

export function RegisteredVia({
  clients,
}: {
  clients?: RedirectClient[];
}): JSX.Element {
  const sources = [
    ...new Set(
      clients?.map((client) =>
        Object.hasOwn(registrationSources, client.source)
          ? client.source
          : "registered",
      ),
    ),
  ];
  if (!sources.length) return <span className="text-muted-foreground">—</span>;
  return (
    <span className="flex flex-wrap justify-end gap-1">
      {sources.map((source) => (
        <span
          key={source}
          title={registrationSources[source]?.title}
          className="bg-background text-muted-foreground border px-1.5 py-0.5 text-xs whitespace-nowrap"
        >
          {registrationSources[source]?.label}
        </span>
      ))}
    </span>
  );
}

export function RedirectImpact({
  clients,
  allowed,
  restrictionEnabled = true,
  showSuccess = true,
}: {
  clients: RedirectClient[];
  allowed: Set<string>;
  restrictionEnabled?: boolean;
  showSuccess?: boolean;
}): JSX.Element | null {
  const { blockedClients, blockedByHost, unsupportedClients } = redirectImpact(
    clients,
    allowed,
  );
  const count = restrictionEnabled
    ? blockedClients.size
    : unsupportedClients.size;
  if (!count && !showSuccess) return null;
  const clientCount = `${count} registered ${count === 1 ? "client has" : "clients have"}`;
  const Icon = count ? AlertTriangleIcon : CheckIcon;
  return (
    <div
      className={cn(
        "flex gap-2 border p-3 text-sm",
        count
          ? "border-amber-600/30 bg-amber-500/10"
          : "border-emerald-600/30 bg-emerald-500/10",
      )}
    >
      <Icon
        className={cn(
          "mt-0.5 size-4 shrink-0",
          count
            ? "text-amber-700 dark:text-amber-400"
            : "text-emerald-700 dark:text-emerald-400",
        )}
        aria-hidden="true"
      />
      <div className="min-w-0 space-y-1">
        <p className="font-medium" role="status">
          {count
            ? `${clientCount} ${restrictionEnabled ? "at least one blocked redirect" : "a redirect that requires restriction to stay off"}`
            : clients.length
              ? "All registered redirects stay allowed"
              : "No registered clients to affect"}
        </p>
        {restrictionEnabled && blockedByHost.size > 0 && (
          <ul
            aria-label="Blocked redirect hosts"
            className="text-muted-foreground space-y-1"
          >
            {sortedHosts(blockedByHost.keys()).map((host) => (
              <li
                key={host}
                className="flex flex-wrap items-baseline gap-x-2 break-words"
              >
                <code className="break-all">{host}</code>
                <span>
                  {blockedByHost
                    .get(host)
                    ?.map((client) => client.name)
                    .join(", ")}
                </span>
              </li>
            ))}
          </ul>
        )}
        {unsupportedClients.size > 0 && (
          <p className="text-muted-foreground break-words">
            {restrictionEnabled
              ? "Redirects that do not support exact host matching are also blocked: "
              : "These redirects do not support exact host matching: "}
            {[...unsupportedClients.values()]
              .map((client) => client.name)
              .join(", ")}
            .
          </p>
        )}
      </div>
    </div>
  );
}

export function RedirectHostsEditor({
  saved,
  registeredClients,
  disabled,
  isPending,
  error,
  onClose,
  onRestoreFocus,
  onSave,
}: {
  saved: string[];
  registeredClients?: RedirectClient[];
  disabled: boolean;
  isPending: boolean;
  error: Error | null;
  onClose: () => void;
  onRestoreFocus: () => void;
  onSave: (hosts: string[]) => void;
}): JSX.Element {
  const [baseline] = useState(saved);
  const restricted = baseline.length > 0;
  const current = indexRedirectClients(registeredClients ?? []);
  const [selected, setSelected] = useState(
    () => new Set(restricted ? baseline : current.keys()),
  );
  const [custom, setCustom] = useState(
    () => new Set(baseline.filter((host) => !current.has(host))),
  );
  const [review, setReview] = useState(false);
  const [submitted, setSubmitted] = useState(false);
  const [input, setInput] = useState("");
  const [message, setMessage] = useState<{ text: string; error?: boolean }>();
  const inputRef = useRef<HTMLInputElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);
  const titleRef = useRef<HTMLHeadingElement>(null);
  const inputId = useId();
  const pickerHosts = sortedHosts([...current.keys(), ...custom, ...selected]);
  const baselineSet = new Set(baseline);
  const changed =
    [...selected].filter((host) => !baselineSet.has(host)).length +
    baseline.filter((host) => !selected.has(host)).length;
  const stale = baseline.join("\n") !== saved.join("\n");
  const actionsDisabled = disabled || isPending || stale || !registeredClients;
  const validDraft = selected.size > 0 && selected.size <= MAX_REDIRECT_HOSTS;
  const canSave =
    !actionsDisabled && validDraft && (!restricted || changed > 0);

  function setStep(next: boolean) {
    setReview(next);
    bodyRef.current?.scrollTo?.({ top: 0 });
    titleRef.current?.focus();
  }

  function addHost(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (actionsDisabled) return;
    const result = parseRedirectHost(input);
    inputRef.current?.focus();
    if ("error" in result) {
      setMessage({ text: result.error, error: true });
      return;
    }
    const { host, fromUrl } = result;
    if (selected.has(host)) {
      setMessage({ text: `${host} is already on the list.`, error: true });
      return;
    }
    setSelected((previous) => new Set([...previous, host]));
    if (!current.has(host))
      setCustom((previous) => new Set([...previous, host]));
    setInput("");
    setMessage({
      text:
        current.has(host) || custom.has(host)
          ? `Selected ${host} again.`
          : `Added ${host}${fromUrl ? " from the URL" : ""}.`,
    });
  }

  function toggleHost(host: string, checked: boolean) {
    setSelected((previous) => {
      const next = new Set(previous);
      if (checked) next.add(host);
      else next.delete(host);
      return next;
    });
  }

  return (
    <Sheet
      open
      onOpenChange={(open) => {
        if (!open && !isPending) onClose();
      }}
    >
      <SheetContent
        className="w-full gap-0 sm:max-w-[38rem]"
        showCloseButton={!isPending}
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          onRestoreFocus();
        }}
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          titleRef.current?.focus();
        }}
      >
        <SheetHeader className="shrink-0 border-b p-5 pr-12">
          <SheetTitle
            ref={titleRef}
            tabIndex={-1}
            className="text-lg outline-none"
          >
            {restricted
              ? "Edit allowed redirect hosts"
              : "Restrict redirect hosts"}
          </SheetTitle>
          <SheetDescription>
            Only the exact hosts you allow can receive sign-in redirects. Port
            and path don’t matter.
          </SheetDescription>
          <ol
            aria-label="Progress"
            className="mt-3 flex flex-wrap items-center gap-4 text-sm"
          >
            {["Choose hosts", "Review"].map((label, index) => {
              const active = review === (index === 1);
              return (
                <li
                  key={label}
                  aria-current={active ? "step" : undefined}
                  className={cn(
                    "flex items-center gap-1.5",
                    active ? "font-semibold" : "text-muted-foreground",
                  )}
                >
                  <span
                    className={cn(
                      "inline-grid size-6 place-items-center border text-xs",
                      active &&
                        "bg-primary text-primary-foreground border-primary",
                    )}
                  >
                    {index + 1}
                  </span>
                  {label}
                </li>
              );
            })}
          </ol>
        </SheetHeader>
        <div
          ref={bodyRef}
          className="min-h-0 flex-1 space-y-5 overflow-y-auto p-5"
        >
          {stale && (
            <p role="alert" className="text-destructive text-sm">
              The saved restriction changed. Close this sheet and reopen it to
              continue.
            </p>
          )}
          {!registeredClients && (
            <p role="status" className="text-muted-foreground text-sm">
              Registered redirects are unavailable. Load the inventory before
              saving.
            </p>
          )}
          {review ? (
            <div className="space-y-3">
              <h3 className="text-sm font-semibold">Review changes</h3>
              <p className="text-muted-foreground text-sm">
                {restricted
                  ? changed === 0
                    ? "You haven’t changed anything yet."
                    : `${changed} ${changed === 1 ? "change" : "changes"} to the allowed hosts.`
                  : `Only ${hostCount(selected.size)} will be allowed. All other redirects will be rejected.`}
              </p>
              <ul aria-label="Host changes" className="divide-y border">
                {sortedHosts([...current.keys(), ...baseline, ...selected]).map(
                  (host) => {
                    const isSelected = selected.has(host);
                    const wasSaved = baselineSet.has(host);
                    const kind = isSelected
                      ? wasSaved
                        ? "Unchanged"
                        : restricted
                          ? "Added"
                          : "Allow"
                      : wasSaved
                        ? "Removed"
                        : "Blocked";
                    const tone =
                      kind === "Removed"
                        ? "text-destructive"
                        : kind === "Blocked"
                          ? "text-amber-700 dark:text-amber-400"
                          : isSelected && !wasSaved
                            ? "text-emerald-700 dark:text-emerald-400"
                            : "text-muted-foreground";
                    return (
                      <li
                        key={host}
                        className="flex items-start gap-3 p-3 text-sm"
                      >
                        <span
                          aria-hidden="true"
                          className={cn(
                            "w-3 shrink-0 text-center font-semibold",
                            tone,
                          )}
                        >
                          {isSelected
                            ? wasSaved
                              ? "="
                              : "+"
                            : wasSaved
                              ? "−"
                              : "!"}
                        </span>
                        <span className="min-w-0 flex-1">
                          <code className="block break-all">{host}</code>
                          <span className="text-muted-foreground text-xs break-words">
                            {current
                              .get(host)
                              ?.map((client) => client.name)
                              .join(", ") ?? "Not used by any client yet"}
                          </span>
                        </span>
                        <span
                          className={cn("border px-1.5 py-0.5 text-xs", tone)}
                        >
                          {kind}
                        </span>
                      </li>
                    );
                  },
                )}
              </ul>
            </div>
          ) : (
            <div className="space-y-2">
              <h3 className="text-sm font-semibold">Hosts</h3>
              <p className="text-muted-foreground text-sm">
                {restricted
                  ? "Select the hosts you want to keep allowing."
                  : "Hosts already registered are selected to help keep clients working. Deselect any you don’t want to allow."}
              </p>
              <div className="border">
                <div className="bg-muted/40 text-muted-foreground flex items-center justify-between gap-2 px-3 py-2.5 text-xs font-medium">
                  <label className="flex items-center gap-2">
                    <Checkbox
                      aria-label="Select all hosts"
                      disabled={actionsDisabled || !pickerHosts.length}
                      checked={
                        selected.size > 0 &&
                        (selected.size === pickerHosts.length ||
                          "indeterminate")
                      }
                      onCheckedChange={(checked) =>
                        setSelected(new Set(checked ? pickerHosts : []))
                      }
                    />
                    Host
                  </label>
                  <span>Registered via</span>
                </div>
                {pickerHosts.length === 0 && (
                  <p className="text-muted-foreground border-t px-3 py-3 text-sm">
                    No registered redirect hosts yet.
                  </p>
                )}
                <ul className="divide-y border-t empty:hidden">
                  {pickerHosts.map((host) => {
                    const clients = current.get(host);
                    return (
                      <li
                        key={host}
                        className="flex items-center justify-between gap-2 px-3 py-2.5 text-sm"
                      >
                        <label className="flex min-w-0 flex-1 cursor-pointer items-start gap-2">
                          <Checkbox
                            className="mt-0.5"
                            aria-label={host}
                            disabled={actionsDisabled}
                            checked={selected.has(host)}
                            onCheckedChange={(checked) =>
                              toggleHost(host, checked === true)
                            }
                          />
                          <span className="min-w-0">
                            <code className="block break-all">{host}</code>
                            <span className="text-muted-foreground text-xs break-words">
                              {clients
                                ?.map((client) => client.name)
                                .join(", ") ?? "Not used by any client yet"}
                            </span>
                          </span>
                        </label>
                        {clients ? (
                          <RegisteredVia clients={clients} />
                        ) : (
                          <div className="flex shrink-0 items-center gap-1">
                            <span className="text-muted-foreground border px-1.5 py-0.5 text-xs">
                              {baselineSet.has(host) ? "Custom" : "Added"}
                            </span>
                            <Button
                              size="sm"
                              aria-label={`Remove ${host}`}
                              variant="tertiary"
                              disabled={actionsDisabled}
                              onClick={() => {
                                setCustom(
                                  (previous) =>
                                    new Set(
                                      [...previous].filter(
                                        (item) => item !== host,
                                      ),
                                    ),
                                );
                                toggleHost(host, false);
                                inputRef.current?.focus();
                              }}
                            >
                              <Button.LeftIcon>
                                <XIcon />
                              </Button.LeftIcon>
                            </Button>
                          </div>
                        )}
                      </li>
                    );
                  })}
                </ul>
                <form onSubmit={addHost} className="space-y-2 border-t p-3">
                  <label htmlFor={inputId} className="text-sm font-medium">
                    Add a host
                  </label>
                  <div className="flex gap-2">
                    <input
                      ref={inputRef}
                      id={inputId}
                      value={input}
                      disabled={actionsDisabled}
                      type="text"
                      autoComplete="off"
                      spellCheck={false}
                      autoCapitalize="none"
                      placeholder="auth.example.com or a full redirect URL"
                      aria-invalid={message?.error || undefined}
                      aria-describedby={`${inputId}-help`}
                      className="border-input bg-background focus-visible:ring-ring/40 min-w-0 flex-1 border px-2 font-mono text-sm outline-none focus-visible:ring-1"
                      onChange={(event) => {
                        setInput(event.target.value);
                        setMessage(undefined);
                      }}
                    />
                    <Button
                      type="submit"
                      size="sm"
                      variant="secondary"
                      disabled={actionsDisabled}
                    >
                      <Button.LeftIcon>
                        <PlusIcon />
                      </Button.LeftIcon>
                      <Button.Text>Add</Button.Text>
                    </Button>
                  </div>
                  <p
                    id={`${inputId}-help`}
                    role="status"
                    className={cn(
                      "text-xs break-words",
                      message?.error
                        ? "text-destructive"
                        : "text-muted-foreground",
                    )}
                  >
                    {message?.text ??
                      "Paste a host or a whole redirect URL. Only the host is kept."}
                  </p>
                </form>
              </div>
            </div>
          )}
          {registeredClients && (
            <RedirectImpact clients={registeredClients} allowed={selected} />
          )}
          {submitted && error && (
            <p role="alert" className="text-destructive text-sm">
              {error.message}
            </p>
          )}
        </div>
        <SheetFooter className="shrink-0 flex-row flex-wrap items-center justify-between border-t p-5">
          <p role="status" className="text-muted-foreground text-xs">
            {review
              ? "Takes effect on the next sign-in"
              : selected.size > MAX_REDIRECT_HOSTS
                ? `Choose at most ${MAX_REDIRECT_HOSTS} hosts to continue.`
                : selected.size === 0
                  ? "Choose at least one host to continue."
                  : `${hostCount(selected.size)} selected`}
          </p>
          <div className="ml-auto flex items-center gap-2">
            {review ? (
              <>
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={isPending}
                  onClick={() => setStep(false)}
                >
                  Back
                </Button>
                <Button
                  size="sm"
                  disabled={!canSave}
                  onClick={() => {
                    if (canSave) {
                      setSubmitted(true);
                      onSave(sortedHosts(selected));
                    }
                  }}
                >
                  {!restricted && (
                    <Button.LeftIcon>
                      <LockIcon />
                    </Button.LeftIcon>
                  )}
                  <Button.Text>
                    {isPending
                      ? "Saving…"
                      : restricted
                        ? "Save changes"
                        : "Turn on restriction"}
                  </Button.Text>
                </Button>
              </>
            ) : (
              <>
                <Button size="sm" variant="tertiary" onClick={onClose}>
                  Cancel
                </Button>
                <Button
                  size="sm"
                  disabled={actionsDisabled || !validDraft}
                  onClick={() => {
                    if (input.trim()) {
                      setMessage({
                        text: "Add this host or clear the field first.",
                        error: true,
                      });
                      inputRef.current?.focus();
                      return;
                    }
                    setStep(true);
                  }}
                >
                  <Button.Text>Review</Button.Text>
                  <Button.RightIcon>
                    <ArrowRightIcon />
                  </Button.RightIcon>
                </Button>
              </>
            )}
          </div>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}

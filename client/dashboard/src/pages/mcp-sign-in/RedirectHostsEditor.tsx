import * as Dialog from "@radix-ui/react-dialog";
import {
  ArrowRightIcon,
  CheckIcon,
  InfoIcon,
  PlusIcon,
  XIcon,
} from "lucide-react";
import {
  type FormEvent,
  type ReactNode,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { cn } from "@/lib/utils";
import {
  hostCount,
  indexRedirectClients,
  MAX_REDIRECT_HOSTS,
  parseRedirectHost,
  redirectImpact,
  redirectImpactTitle,
  sortedHosts,
  type RedirectClient,
} from "./redirectHosts";
import "./redirect-hosts-editor.css";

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
  if (!sources.length) return <span>—</span>;
  return (
    <span className="rh-via">
      {sources.map((source) => (
        <span
          key={source}
          title={registrationSources[source]?.title}
          className="rh-tag"
        >
          {registrationSources[source]?.label}
        </span>
      ))}
    </span>
  );
}

function WarningIcon() {
  return (
    <svg
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      aria-hidden="true"
    >
      <path
        d="m12 3 10 17H2zm0 6v4m0 3h.01"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function RedirectCallout({
  kind,
  title,
  children,
}: {
  kind: "warn" | "ok" | "info";
  title: string;
  children: ReactNode;
}) {
  const Icon = { warn: WarningIcon, ok: CheckIcon, info: InfoIcon }[kind];
  return (
    <div className="rh-callout" data-kind={kind}>
      <Icon aria-hidden="true" />
      <div>
        <strong>{title}</strong>
        {children}
      </div>
    </div>
  );
}

function RedirectImpact({
  clients,
  allowed,
  restricted,
  initiallySelected,
}: {
  clients: RedirectClient[];
  allowed: Set<string>;
  restricted: boolean;
  initiallySelected: Set<string>;
}): JSX.Element {
  if (!allowed.size) {
    return (
      <RedirectCallout kind="info" title="Choose at least one host">
        <p>Select at least one host to turn on the restriction.</p>
      </RedirectCallout>
    );
  }

  const { fullyBlocked, partiallyBlocked, blockedByHost, unsupportedClients } =
    redirectImpact(clients, allowed);
  const title = redirectImpactTitle(fullyBlocked, partiallyBlocked);
  if (!title) {
    const clientCount = new Set(clients.map((client) => client.id)).size;
    return (
      <RedirectCallout
        kind="ok"
        title={
          clientCount
            ? `No callback hosts outside the list for ${clientCount} registered ${clientCount === 1 ? "client" : "clients"}`
            : "No registered clients to affect"
        }
      >
        <p>
          {clientCount
            ? "Every callback host in the registration inventory is on the list. This checks host restriction only; Speakeasy's other callback checks still apply."
            : "Sign-ins will need to use a callback host on the list."}
        </p>
      </RedirectCallout>
    );
  }

  return (
    <RedirectCallout kind="warn" title={title}>
      {blockedByHost.size > 0 && (
        <>
          <p>
            {partiallyBlocked ||
            unsupportedClients.size ||
            restricted ||
            ![...blockedByHost.keys()].every((host) =>
              initiallySelected.has(host),
            )
              ? "These callback hosts are outside the list."
              : "These callback hosts are ones you cleared."}
          </p>
          <ul aria-label="Blocked redirect hosts">
            {sortedHosts(blockedByHost.keys()).map((host) => (
              <li key={host}>
                <code className="rh-host">{host}</code>
                <span>
                  {blockedByHost
                    .get(host)
                    ?.map((client) => client.name)
                    .join(", ")}
                </span>
              </li>
            ))}
          </ul>
        </>
      )}
      {[...blockedByHost.values()].some((affected) =>
        affected.some((client) => client.source === "cimd"),
      ) && (
        <p>
          Clients that publish a metadata document can list different callbacks
          when it refreshes, so they may not need these hosts.
        </p>
      )}
      {unsupportedClients.size > 0 && (
        <p>
          Redirects that do not support exact host matching are blocked:{" "}
          {[...unsupportedClients.values()]
            .map((client) => client.name)
            .join(", ")}
          .
        </p>
      )}
    </RedirectCallout>
  );
}

const changes = {
  keep: { mark: "=", label: "Unchanged" },
  allow: { mark: "+", label: "Allow", tone: "ok" },
  add: { mark: "+", label: "Added", tone: "info" },
  remove: { mark: "−", label: "Removed", tone: "bad" },
  block: { mark: "!", label: "Blocked", tone: "warn" },
};

export function RedirectHostsEditor({
  issuerSlug,
  saved,
  registeredClients,
  inventoryLoading,
  retryInventory,
  disabled,
  isPending,
  error,
  onClose,
  onRestoreFocus,
  onSave,
}: {
  issuerSlug: string;
  saved: string[];
  registeredClients?: RedirectClient[];
  inventoryLoading?: boolean;
  retryInventory?: () => void;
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
  // The hosts selected when the editor opened. Only these can have been
  // cleared by the administrator; a host a refresh adds never was selected.
  const [initiallySelected] = useState(
    () => new Set(restricted ? baseline : current.keys()),
  );
  const [selected, setSelected] = useState(() => new Set(initiallySelected));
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
  const reviewHeadingRef = useRef<HTMLHeadingElement>(null);
  const stepButtonRef = useRef<HTMLButtonElement>(null);
  const stepChanged = useRef(false);
  const selectAllRef = useRef<HTMLInputElement>(null);
  const inputId = useId();
  const impactId = useId();
  // Inspect's OAuth callback is on the current dashboard origin.
  const dashboardHost = parseRedirectHost(window.location.hostname);
  const blockedInspectHost =
    selected.size > 0 &&
    "host" in dashboardHost &&
    !selected.has(dashboardHost.host)
      ? dashboardHost.host
      : undefined;
  const pickerHosts = sortedHosts([...current.keys(), ...custom, ...selected]);
  const allChecked =
    pickerHosts.length > 0 && pickerHosts.every((host) => selected.has(host));
  const mixed = selected.size > 0 && !allChecked;
  const baselineSet = new Set(baseline);
  const changed =
    [...selected].filter((host) => !baselineSet.has(host)).length +
    baseline.filter((host) => !selected.has(host)).length;
  const stale = baseline.join("\n") !== saved.join("\n");
  const actionsDisabled =
    disabled || isPending || stale || inventoryLoading || !registeredClients;
  const validDraft = selected.size > 0 && selected.size <= MAX_REDIRECT_HOSTS;
  const canSave =
    !actionsDisabled && validDraft && (!restricted || changed > 0);

  useLayoutEffect(() => {
    if (selectAllRef.current) selectAllRef.current.indeterminate = mixed;
  }, [mixed, review]);

  useLayoutEffect(() => {
    if (!stepChanged.current) return;
    stepChanged.current = false;
    if (bodyRef.current) bodyRef.current.scrollTop = 0;
    if (review) {
      reviewHeadingRef.current?.focus();
      return;
    }
    const stepButton = stepButtonRef.current;
    if (stepButton?.disabled) titleRef.current?.focus();
    else stepButton?.focus();
  }, [review]);

  function setStep(next: boolean) {
    stepChanged.current = true;
    setReview(next);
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

  function hostDetails(host: string) {
    return (
      <span className="rh-pick-main">
        <code className="rh-host">{host}</code>
        <span className="rh-sub">
          {current
            .get(host)
            ?.map((client) => client.name)
            .join(", ") || "Not used by any client yet"}
        </span>
      </span>
    );
  }

  return (
    <Dialog.Root
      open
      onOpenChange={(open) => {
        if (!open && !isPending) onClose();
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className="rh-editor-overlay" />
        <Dialog.Content
          className="rh-editor"
          aria-busy={isPending}
          onCloseAutoFocus={(event) => {
            event.preventDefault();
            onRestoreFocus();
          }}
          onOpenAutoFocus={(event) => {
            event.preventDefault();
            titleRef.current?.focus();
          }}
        >
          <header className="rh-editor-head">
            <div className="rh-editor-top">
              <div>
                <Dialog.Title ref={titleRef} tabIndex={-1}>
                  {restricted
                    ? "Edit allowed redirect hosts"
                    : "Restrict redirect hosts"}
                </Dialog.Title>
                <Dialog.Description>{issuerSlug}</Dialog.Description>
              </div>
              <Dialog.Close
                aria-label="Close"
                className="rh-button rh-close"
                disabled={isPending}
              >
                <XIcon aria-hidden="true" />
              </Dialog.Close>
            </div>
            <ol aria-label="Progress" className="rh-steps">
              <li
                aria-current={!review ? "step" : undefined}
                data-done={review || undefined}
              >
                <b aria-hidden="true">1</b>Choose hosts
              </li>
              <li aria-current={review ? "step" : undefined}>
                <b aria-hidden="true">2</b>Review
              </li>
            </ol>
          </header>
          <div ref={bodyRef} className="rh-editor-body">
            {stale && (
              <p role="alert" className="rh-field-error">
                The saved restriction changed. Close this sheet and reopen it to
                continue.
              </p>
            )}
            {!registeredClients && !inventoryLoading && (
              <div className="space-y-2">
                <p role="status" className="rh-intro">
                  Registered redirects are unavailable. Load the inventory
                  before saving.
                </p>
                {retryInventory && (
                  <button
                    type="button"
                    className="rh-button"
                    data-variant="secondary"
                    onClick={retryInventory}
                  >
                    Retry inventory
                  </button>
                )}
              </div>
            )}
            {disabled && (
              <p role="status" className="rh-intro">
                You don’t have permission to edit the allowed redirect hosts.
              </p>
            )}
            {inventoryLoading && (
              <p role="status" className="rh-intro">
                Refreshing registered redirect hosts…
              </p>
            )}
            {review ? (
              <section>
                <h3 className="rh-label" ref={reviewHeadingRef} tabIndex={-1}>
                  What changes
                </h3>
                <p className="rh-intro">
                  {restricted
                    ? changed === 0
                      ? "You haven’t changed anything yet."
                      : `${changed} ${changed === 1 ? "change" : "changes"} to the allowed hosts.`
                    : `Only these ${hostCount(selected.size)} will be allowed. Everything else is rejected.`}
                </p>
                <p className="rh-intro">
                  Changes take effect immediately and can interrupt sign-ins
                  already in progress.
                </p>
                <ul aria-label="Host changes" className="rh-pick rh-diff">
                  {sortedHosts([
                    ...current.keys(),
                    ...baseline,
                    ...selected,
                  ]).map((host) => {
                    const kind = selected.has(host)
                      ? baselineSet.has(host)
                        ? "keep"
                        : restricted
                          ? "add"
                          : "allow"
                      : baselineSet.has(host)
                        ? "remove"
                        : "block";
                    const change = changes[kind];
                    return (
                      <li key={host}>
                        <span
                          className="rh-mark"
                          data-change={kind}
                          aria-hidden="true"
                        >
                          {change.mark}
                        </span>
                        {hostDetails(host)}
                        <span
                          className="rh-tag"
                          data-tone={"tone" in change ? change.tone : undefined}
                        >
                          {change.label}
                        </span>
                      </li>
                    );
                  })}
                </ul>
              </section>
            ) : (
              <section>
                <h3 className="rh-label">Hosts</h3>
                <p className="rh-intro">
                  {restricted
                    ? "Clear a host to stop allowing it. Hosts in use by clients are listed even when cleared, so you can see who is affected."
                    : current.size
                      ? `We selected all ${hostCount(current.size)} found in this sign-in’s client registrations.`
                      : "Add a host to control where clients can send people after sign-in."}
                </p>
                <div className="rh-pick">
                  <div className="rh-pick-head">
                    <label className="rh-pick-hit">
                      <input
                        ref={selectAllRef}
                        type="checkbox"
                        aria-label="Select all hosts"
                        checked={allChecked}
                        disabled={actionsDisabled || pickerHosts.length === 0}
                        onChange={(event) =>
                          setSelected(
                            new Set(event.target.checked ? pickerHosts : []),
                          )
                        }
                      />
                      <span>Host</span>
                    </label>
                    <span>Registered via</span>
                  </div>
                  {pickerHosts.length === 0 && (
                    <p className="rh-empty">
                      No registered redirect hosts yet.
                    </p>
                  )}
                  <ul>
                    {pickerHosts.map((host) => (
                      <li
                        key={host}
                        className="rh-pick-row"
                        data-cleared={!selected.has(host) || undefined}
                      >
                        <label className="rh-pick-hit">
                          <input
                            type="checkbox"
                            aria-label={host}
                            checked={selected.has(host)}
                            disabled={actionsDisabled}
                            onChange={(event) =>
                              toggleHost(host, event.target.checked)
                            }
                          />
                          {hostDetails(host)}
                        </label>
                        <span className="rh-pick-meta">
                          {current.has(host) ? (
                            <RegisteredVia clients={current.get(host)} />
                          ) : (
                            <>
                              <span
                                className="rh-tag"
                                data-tone={
                                  baselineSet.has(host) ? undefined : "info"
                                }
                              >
                                {baselineSet.has(host) ? "Saved" : "Added"}
                              </span>
                              <button
                                className="rh-button rh-remove"
                                type="button"
                                aria-label={`Remove ${host}`}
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
                                <XIcon aria-hidden="true" />
                              </button>
                            </>
                          )}
                        </span>
                      </li>
                    ))}
                  </ul>
                  <form
                    className="rh-add"
                    autoComplete="off"
                    noValidate
                    onSubmit={addHost}
                  >
                    <label htmlFor={inputId}>Add a host</label>
                    <div className="rh-add-row">
                      <input
                        ref={inputRef}
                        id={inputId}
                        value={input}
                        disabled={actionsDisabled}
                        type="text"
                        spellCheck={false}
                        autoCapitalize="none"
                        aria-describedby={`${inputId}-help`}
                        aria-invalid={message?.error || undefined}
                        placeholder="auth.example.com or a full redirect URL"
                        onChange={(event) => {
                          setInput(event.target.value);
                          setMessage(undefined);
                        }}
                      />
                      <button
                        type="submit"
                        className="rh-button rh-add-button"
                        data-variant="secondary"
                        disabled={actionsDisabled}
                      >
                        <PlusIcon aria-hidden="true" />
                        Add
                      </button>
                    </div>
                    <p
                      id={`${inputId}-help`}
                      role="status"
                      className={cn(
                        "rh-field-note",
                        message &&
                          (message.error
                            ? "rh-field-error"
                            : "rh-field-success"),
                      )}
                    >
                      {message?.text ??
                        "Paste a host or a whole redirect URL. Only the host is kept."}
                    </p>
                  </form>
                </div>
              </section>
            )}
            <div id={impactId} className="space-y-3">
              {registeredClients && (
                <RedirectImpact
                  clients={registeredClients}
                  allowed={selected}
                  restricted={restricted}
                  initiallySelected={initiallySelected}
                />
              )}
              {blockedInspectHost && (
                <RedirectCallout
                  kind="warn"
                  title="Dashboard Inspect sign-in is blocked"
                >
                  <p>
                    Add <code className="rh-host">{blockedInspectHost}</code> to
                    allow Inspect sign-in from this dashboard.
                  </p>
                </RedirectCallout>
              )}
            </div>
            {review && (
              <section>
                <h3 className="rh-label rh-rules-label">How matching works</h3>
                <ul className="rh-rules">
                  <li>
                    <CheckIcon aria-hidden="true" />
                    <span>
                      Hosts match exactly.{" "}
                      <code className="rh-host">auth.example.com</code> doesn’t
                      cover <code className="rh-host">eu.auth.example.com</code>
                      .
                    </span>
                  </li>
                  <li>
                    <CheckIcon aria-hidden="true" />
                    <span>
                      Port and path aren’t checked, so{" "}
                      <code className="rh-host">127.0.0.1</code> covers any
                      local port.
                    </span>
                  </li>
                  <li>
                    <CheckIcon aria-hidden="true" />
                    <span>
                      Registration requests must use only these hosts. For
                      clients that use a metadata document, only the redirect
                      URI used at sign-in is checked against this list.
                    </span>
                  </li>
                  <li>
                    <CheckIcon aria-hidden="true" />
                    <span>
                      Dashboard Inspect sign-in also requires the dashboard’s
                      callback host to be on the list.
                    </span>
                  </li>
                </ul>
              </section>
            )}
            {submitted && error && (
              <p role="alert" className="rh-field-error">
                {error.message}
              </p>
            )}
          </div>
          <footer className="rh-editor-foot">
            <p role="status" className="rh-count">
              {!review &&
                (selected.size > MAX_REDIRECT_HOSTS
                  ? `Choose at most ${MAX_REDIRECT_HOSTS} hosts to continue.`
                  : `${selected.size} of ${pickerHosts.length} selected`)}
            </p>
            <div className="rh-actions">
              {review ? (
                <>
                  <button
                    type="button"
                    className="rh-button"
                    data-variant="secondary"
                    disabled={isPending}
                    onClick={() => setStep(false)}
                  >
                    Back
                  </button>
                  <button
                    type="button"
                    className="rh-button"
                    data-variant="primary"
                    disabled={!canSave}
                    aria-describedby={impactId}
                    onClick={() => {
                      if (canSave) {
                        setSubmitted(true);
                        onSave(sortedHosts(selected));
                      }
                    }}
                  >
                    {!restricted && (
                      <svg
                        viewBox="0 0 24 24"
                        fill="none"
                        stroke="currentColor"
                        aria-hidden="true"
                      >
                        <rect x="5" y="11" width="14" height="10" rx="1" />
                        <path d="M8 11V7a4 4 0 1 1 8 0v4" />
                      </svg>
                    )}
                    {isPending
                      ? "Saving…"
                      : restricted
                        ? "Save changes"
                        : "Turn on restriction"}
                  </button>
                </>
              ) : (
                <>
                  <Dialog.Close className="rh-button" disabled={isPending}>
                    Cancel
                  </Dialog.Close>
                  <button
                    ref={stepButtonRef}
                    type="button"
                    className="rh-button"
                    data-variant="primary"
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
                    Review
                    <ArrowRightIcon aria-hidden="true" />
                  </button>
                </>
              )}
            </div>
          </footer>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

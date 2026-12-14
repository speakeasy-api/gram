import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { Spinner } from "@/components/ui/Spinner";
import { useEffect, useState } from "react";
import { AlertCircle, Check, Copy, Download } from "lucide-react";
import { codeToHtml, type BundledLanguage } from "shiki";
import { Button } from "@/components/ui/Button";
import { Link } from "@/components/ui/Link";
import { useIdleKeyRevocationNotice } from "@/pages/org/idle-key-revocation";
import { useObservabilityPluginDownload } from "@/pages/plugins/useObservabilityPluginDownload";
import type { PlatformSetupStep } from "../types";
import { usePlatformPlaceholders } from "./platform-setup-values";

function HighlightedCode({
  code,
  language,
}: {
  code: string;
  language?: string;
}): JSX.Element {
  const [html, setHtml] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    // Drop the previous highlight immediately: shiki resolves asynchronously,
    // and holding the old HTML until it does leaves one platform's snippet on
    // screen under another's heading.
    setHtml(null);
    codeToHtml(code, {
      lang: (language as BundledLanguage) ?? "text",
      theme: "github-dark-default",
      transformers: [
        {
          pre(node) {
            node.properties.class =
              "px-3 pb-3 text-[13px] leading-relaxed whitespace-pre-wrap break-all max-h-[400px] overflow-y-auto !bg-transparent";
          },
        },
      ],
    })
      .then((out) => {
        if (!cancelled) setHtml(out);
      })
      .catch(() => {
        if (!cancelled) setHtml(null);
      });
    return () => {
      cancelled = true;
    };
  }, [code, language]);

  if (html) {
    return (
      <div
        className="text-zinc-200"
        dangerouslySetInnerHTML={{ __html: html }}
      />
    );
  }
  return (
    <pre className="max-h-[400px] overflow-y-auto px-3 pb-3 text-[13px] leading-relaxed break-all whitespace-pre-wrap">
      <code className="text-zinc-200">{code}</code>
    </pre>
  );
}

function CopyableSetupValue({
  label,
  value,
  displayValue,
}: {
  label: string;
  value?: string;
  displayValue?: string;
}): JSX.Element {
  const [status, setStatus] = useState<"idle" | "copied" | "error">("idle");
  useEffect(() => {
    setStatus("idle");
  }, [value]);
  useEffect(() => {
    if (status !== "copied") return;
    const timer = setTimeout(() => setStatus("idle"), 2000);
    return () => clearTimeout(timer);
  }, [status]);

  async function copy(): Promise<void> {
    if (value === undefined) return;
    try {
      await navigator.clipboard.writeText(value);
      setStatus("copied");
    } catch {
      setStatus("error");
    }
  }

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-3">
        <span className="text-foreground text-sm font-medium">{label}</span>
        <Button
          variant="secondary"
          size="sm"
          aria-label={`Copy ${label}`}
          disabled={value === undefined}
          onClick={() => void copy()}
        >
          <Button.LeftIcon>
            {status === "copied" ? (
              <Check className="h-3 w-3" />
            ) : (
              <Copy className="h-3 w-3" />
            )}
          </Button.LeftIcon>
          <Button.Text>{status === "copied" ? "Copied" : "Copy"}</Button.Text>
        </Button>
      </div>
      <div className="border-border bg-secondary/40 border px-3 py-2">
        <code className="text-foreground text-[13px] break-all">
          {displayValue ?? "Waiting for API key…"}
        </code>
      </div>
      {status === "error" && (
        <p role="alert" className="text-destructive text-xs">
          Couldn't copy. Check clipboard permissions and try again.
        </p>
      )}
    </div>
  );
}

interface PlatformSetupStepBodyProps {
  step: PlatformSetupStep;
  /** Small label above the title, e.g. "Step 2". */
  eyebrow: string;
  apiKey?: string;
  apiKeyPending?: boolean;
  apiKeyError?: string;
  onRetryApiKey: () => void;
  onEligibilityAnswer: (eligible: boolean) => void;
  /** The plan-check answer so far; the picked button is highlighted. */
  eligibleAnswer?: boolean | null;
}

function ObservabilityDownloadButton({
  platform,
  label,
}: NonNullable<PlatformSetupStep["download"]>): JSX.Element {
  const isSupportSession = useIsSupportSession();
  const { isDownloading, download } = useObservabilityPluginDownload(
    platform,
    `observability-${platform}.zip`,
  );
  return (
    <Button
      variant="secondary"
      size="sm"
      disabled={isSupportSession || isDownloading}
      onClick={() => void download()}
    >
      <Button.LeftIcon>
        {isDownloading ? (
          <Spinner className="mr-0" />
        ) : (
          <Download className="h-4 w-4" />
        )}
      </Button.LeftIcon>
      <Button.Text>{label}</Button.Text>
    </Button>
  );
}

// One instruction in a platform's setup: the screenshot, prose, help link,
// snippet and — for a platform that first has to establish it qualifies — the
// eligibility question. Shared by the instrumentation sheet, which shows one
// at a time, and by the setup card sections, which stack them.
export function PlatformSetupStepBody({
  step,
  eyebrow,
  apiKey,
  apiKeyPending = false,
  apiKeyError,
  onRetryApiKey,
  onEligibilityAnswer,
  eligibleAnswer,
}: PlatformSetupStepBodyProps): JSX.Element {
  const { snippetFor, linkFor } = usePlatformPlaceholders();
  const idleKeyNotice = useIdleKeyRevocationNotice();
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timer);
  }, [copied]);

  const snippet = snippetFor(step, apiKey);

  return (
    <div className="space-y-3">
      <p className="text-muted-foreground text-[11px] font-medium tracking-wider uppercase">
        {eyebrow}
      </p>
      <h4 className="text-foreground text-base font-medium">{step.title}</h4>
      {step.screenshot && (
        <figure className="border-border !my-6 overflow-hidden border">
          <img
            src={step.screenshot.src}
            alt={step.screenshot.alt}
            className="w-full"
          />
          {step.screenshot.caption && (
            <figcaption className="border-border bg-secondary/40 text-muted-foreground border-t px-3 py-2 text-xs leading-relaxed">
              {step.screenshot.caption}
            </figcaption>
          )}
        </figure>
      )}
      {step.description && (
        <p className="text-muted-foreground text-sm leading-relaxed">
          {typeof step.description === "string"
            ? step.description
            : step.description.map((part, index) => {
                if (typeof part === "string") return part;
                const value = snippetFor({
                  title: step.title,
                  code: part.code,
                });
                return value ? (
                  <code key={index} className="bg-muted px-1 py-0.5 text-xs">
                    {value}
                  </code>
                ) : (
                  part.fallback
                );
              })}
        </p>
      )}

      {step.helpLink &&
        (() => {
          const { url, linkLabel, sentence } = step.helpLink;
          const [before, after] = sentence.split("{LINK}", 2);
          return (
            <p className="text-muted-foreground text-sm leading-relaxed">
              {before}
              <Link
                href={linkFor(url)}
                target="_blank"
                rel="noopener noreferrer"
                size="sm"
                iconSuffixName="external-link"
              >
                {linkLabel}
              </Link>
              {after}
            </p>
          );
        })()}

      {step.download && <ObservabilityDownloadButton {...step.download} />}

      {step.eligibility && (
        <div className="bg-secondary/40 border-border !mt-6 space-y-4 border p-4">
          <p className="text-foreground text-sm font-medium">
            {step.eligibility.question}
          </p>
          <div className="flex gap-2">
            <Button
              variant={eligibleAnswer === true ? "primary" : "secondary"}
              size="sm"
              className="flex-1"
              aria-pressed={eligibleAnswer === true}
              onClick={() => onEligibilityAnswer(true)}
            >
              <Button.Text>{step.eligibility.yesLabel ?? "Yes"}</Button.Text>
            </Button>
            <Button
              variant={eligibleAnswer === false ? "primary" : "secondary"}
              size="sm"
              className="flex-1"
              aria-pressed={eligibleAnswer === false}
              onClick={() => onEligibilityAnswer(false)}
            >
              <Button.Text>{step.eligibility.noLabel ?? "No"}</Button.Text>
            </Button>
          </div>
        </div>
      )}

      {step.requiresApiKey && apiKeyPending && (
        <div className="text-muted-foreground flex items-center gap-2 text-xs">
          <Spinner className="mr-0 h-3.5 w-3.5" />
          Generating API key…
        </div>
      )}

      {step.requiresApiKey && apiKeyError && (
        <div className="text-destructive bg-destructive/5 border-destructive/20 flex items-start gap-2 border p-2.5 text-xs">
          <AlertCircle className="mt-0.5 h-3.5 w-3.5 flex-shrink-0" />
          <div className="flex-1">
            <p className="font-medium">Couldn't generate an API key</p>
            <p className="text-muted-foreground mt-0.5">{apiKeyError}</p>
            <button
              type="button"
              className="text-foreground mt-1.5 underline underline-offset-2"
              onClick={onRetryApiKey}
            >
              Retry
            </button>
          </div>
        </div>
      )}

      {step.requiresApiKey && apiKey && idleKeyNotice && (
        <p className="text-muted-foreground text-xs">{idleKeyNotice}</p>
      )}

      {step.fields?.map((field) => {
        const fieldStep = {
          title: field.label,
          code: field.value,
          requiresApiKey: field.requiresApiKey,
        };
        return (
          <CopyableSetupValue
            key={field.label}
            label={field.label}
            value={snippetFor(fieldStep, apiKey)}
            displayValue={snippetFor(fieldStep, "••••••••")}
          />
        );
      })}
      {step.afterFields && (
        <p className="text-muted-foreground text-sm">{step.afterFields}</p>
      )}

      {snippet && (
        <div className="overflow-hidden bg-zinc-950">
          <div className="flex items-center justify-between px-3 py-2.5">
            <span className="text-[10px] tracking-wider text-zinc-500 uppercase">
              {step.language ?? "shell"}
            </span>
            <button
              type="button"
              onClick={() => {
                void navigator.clipboard.writeText(snippet);
                setCopied(true);
              }}
              className="flex items-center gap-1 px-2 py-1 text-[11px] font-medium tracking-wider text-zinc-300 uppercase transition-colors hover:bg-zinc-800 hover:text-zinc-100"
            >
              {copied ? (
                <Check className="h-3 w-3" />
              ) : (
                <Copy className="h-3 w-3" />
              )}
              {copied ? "Copied" : "Copy"}
            </button>
          </div>
          <HighlightedCode code={snippet} language={step.language} />
        </div>
      )}
    </div>
  );
}

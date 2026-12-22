import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { Text } from "@/components/ui/Text";
import { cn } from "@/lib/utils";
import { ChevronRight, Plus } from "lucide-react";
import { useCallback, useState } from "react";
import {
  IssuerHeaderLabels,
  IssuerHeaderRow,
  type HeaderDraft,
} from "./IssuerHeaderRow";

const MAX_HEADERS = 16;

/** HTTP token characters except underscore, which some servers read as "-". */
const HEADER_NAME = /^[!#$%&'*+.^`|~0-9a-z-]+$/;

// Match reservedIssuerHeader and toolparams.IsReservedHeader on the server.
const RESERVED_NAME =
  /^(authorization|connection|cookie|dpop|expect|forwarded|host|keep-alive|set-cookie|te|trailer|transfer-encoding|upgrade|user-agent|accept|x-real-ip|x-original-url|x-rewrite-url|x-http-method-override|x-method-override|x-http-method)$/;
const RESERVED_PREFIX =
  /^(accept|content|gram|proxy|speakeasy|x-(forwarded|proxy|gram|speakeasy|envoy))-/;

function headerKey(name: string): string {
  return name.trim().toLowerCase();
}

/** Whether the row still stands for the value saved under its name. */
function isUnchanged(draft: HeaderDraft): boolean {
  return (
    draft.savedName !== undefined &&
    !draft.value &&
    headerKey(draft.name) === headerKey(draft.savedName)
  );
}

/** Why the headers cannot be saved yet, or null when they can. */
function headersProblem(
  drafts: readonly HeaderDraft[],
  urlChanged: boolean,
): string | null {
  for (const draft of drafts) {
    const name = draft.name.trim();
    if (!name) return "Every header needs a name.";
    const key = headerKey(name);
    if (!HEADER_NAME.test(key)) {
      return `“${name}” can't be a header name. Leave out spaces, underscores, and separators such as “:”.`;
    }
    if (RESERVED_NAME.test(key) || RESERVED_PREFIX.test(key)) {
      return `“${name}” can't be used because it controls authentication, routing, or how requests are sent.`;
    }
    if (
      drafts.some((other) => other !== draft && headerKey(other.name) === key)
    ) {
      return `“${name}” is listed twice.`;
    }
    if (isUnchanged(draft)) {
      if (!urlChanged) continue;
      return `Enter the value for “${name}” again, or remove it. Saved values are only sent to the issuer URL they were saved with.`;
    }
    if (!draft.value.trim()) return `Enter a value for “${name}”.`;
  }
  return null;
}

/**
 * The secret headers an Authorization Server gets on every request. Few need
 * any, so they start folded under Advanced. Saved values are never returned: a
 * row left empty keeps its value, which the update sends as an empty string.
 */
export function useIssuerStaticHeaders({
  savedNames = [],
  savedUrl,
  issuerUrl = savedUrl,
  expanded = false,
  onEdit,
}: {
  savedNames?: string[];
  /** The issuer URL the saved values belong to. Drafts reset when it changes. */
  savedUrl?: string;
  /** The issuer URL being edited, when it can differ from the saved one. */
  issuerUrl?: string;
  /** Start open, when headers are the next thing to fill in. */
  expanded?: boolean;
  onEdit?: () => void;
} = {}): {
  fields: JSX.Element;
  value: Record<string, string> | undefined;
  valid: boolean;
  changed: boolean;
  /** Some values are known only to the server, so a draft can't be tried. */
  keepsSaved: boolean;
  reset: () => void;
} {
  const [edits, setEdits] = useState<HeaderDraft[]>();
  const [openChoice, setOpen] = useState<boolean>();
  const reset = useCallback(() => setEdits(undefined), []);
  const [previousUrl, setPreviousUrl] = useState(savedUrl);
  if (previousUrl !== savedUrl) {
    setPreviousUrl(savedUrl);
    reset();
  }

  const drafts =
    edits ??
    savedNames.map((name) => ({ key: name, name, value: "", savedName: name }));
  const changed =
    drafts.length !== savedNames.length || !drafts.every(isUnchanged);
  const urlChanged = issuerUrl?.trim() !== savedUrl?.trim();
  const problem = headersProblem(drafts, urlChanged);
  const valid = problem === null;
  // A row that was only just added isn't a mistake to point out yet.
  const startsBlank = drafts.some(
    ({ name, value, savedName }) => !savedName && !name && !value,
  );
  // Unsaved edits, and a problem that blocks saving, are never folded away.
  const pinnedOpen = changed || !valid;
  const open = pinnedOpen || (openChoice ?? expanded);

  function edit(next: HeaderDraft[] | undefined) {
    onEdit?.();
    // Removing or saving the last header shouldn't fold the panel.
    setOpen(true);
    setEdits(next);
  }

  const fields = (
    <Collapsible open={open} onOpenChange={setOpen}>
      <div className="flex items-center gap-1">
        <CollapsibleTrigger asChild>
          <Button
            type="button"
            variant="tertiary"
            size="sm"
            className="-ml-3"
            disabled={pinnedOpen}
          >
            <Button.LeftIcon>
              <ChevronRight
                aria-hidden="true"
                className={cn(
                  "size-4 transition-transform",
                  open && "rotate-90",
                )}
              />
            </Button.LeftIcon>
            <Button.Text>Advanced</Button.Text>
          </Button>
        </CollapsibleTrigger>
        {drafts.length > 0 && (
          <Badge variant="neutral">
            <Badge.Text>
              {drafts.length} {drafts.length === 1 ? "Header" : "Headers"}
            </Badge.Text>
          </Badge>
        )}
      </div>
      <CollapsibleContent className="space-y-3 pt-3">
        <div className="space-y-1">
          <Text className="block text-sm font-medium">Static headers</Text>
          <Text muted small className="block">
            Secret headers sent with every request to this Authorization Server.
          </Text>
        </div>
        {drafts.length === 0 ? (
          <Text muted small className="block">
            No static headers.
          </Text>
        ) : (
          <div className="divide-y border">
            <IssuerHeaderLabels />
            {drafts.map((draft) => (
              <IssuerHeaderRow
                key={draft.key}
                draft={draft}
                keepsValue={isUnchanged(draft) && !urlChanged}
                onChange={(next) =>
                  edit(drafts.map((other) => (other === draft ? next : other)))
                }
                onRemove={() => edit(drafts.filter((other) => other !== draft))}
              />
            ))}
          </div>
        )}
        {problem && !startsBlank ? (
          <Text muted small className="block" role="status">
            {problem}
          </Text>
        ) : null}
        <div className="flex gap-2">
          {drafts.length < MAX_HEADERS ? (
            <Button
              type="button"
              variant="secondary"
              size="md"
              onClick={() =>
                edit([
                  ...drafts,
                  { key: crypto.randomUUID(), name: "", value: "" },
                ])
              }
            >
              <Button.LeftIcon>
                <Plus className="h-4 w-4" />
              </Button.LeftIcon>
              <Button.Text>Add header</Button.Text>
            </Button>
          ) : null}
          {changed && savedNames.length > 0 ? (
            <Button
              type="button"
              variant="tertiary"
              size="md"
              onClick={() => edit(undefined)}
            >
              <Button.Text>Undo header changes</Button.Text>
            </Button>
          ) : null}
        </div>
      </CollapsibleContent>
    </Collapsible>
  );

  return {
    fields,
    value:
      changed && valid
        ? Object.fromEntries(
            drafts.map(({ name, value }) => [name.trim(), value]),
          )
        : undefined,
    valid,
    changed,
    keepsSaved: !urlChanged && drafts.some(isUnchanged),
    reset,
  };
}

import { Button } from "@/components/ui/Button";
import { Input } from "@/components/ui/Input";
import { cn } from "@/lib/utils";
import { Trash2 } from "lucide-react";

export type HeaderDraft = {
  key: string;
  name: string;
  /** The new value. A saved header starts empty, and empty keeps its value. */
  value: string;
  /** The name the header's value is saved under, if it is saved. */
  savedName?: string;
};

/**
 * One template for the labels and every row, so the columns line up. Narrow
 * screens drop the labels and put the value under the name.
 */
const ROW_GRID =
  "grid grid-cols-[minmax(0,1fr)_3rem] items-center gap-x-3 gap-y-2 md:grid-cols-[minmax(0,1fr)_minmax(0,1.5fr)_3rem]";

export function IssuerHeaderLabels(): JSX.Element {
  return (
    <div className={cn(ROW_GRID, "bg-muted/30 hidden px-3 py-2 md:grid")}>
      <span className="text-eyebrow">Header name</span>
      <span className="text-eyebrow">Value</span>
      <span />
    </div>
  );
}

export function IssuerHeaderRow({
  draft,
  keepsValue,
  onChange,
  onRemove,
}: {
  draft: HeaderDraft;
  keepsValue: boolean;
  onChange: (draft: HeaderDraft) => void;
  onRemove: () => void;
}): JSX.Element {
  return (
    <div className={cn(ROW_GRID, "p-3")}>
      <Input
        aria-label="Header name"
        placeholder="Header name"
        value={draft.name}
        maxLength={128}
        noAutofill
        onChange={(name) => onChange({ ...draft, name })}
      />
      <div className="order-last col-span-2 min-w-0 md:order-none md:col-span-1">
        <Input
          aria-label={`Value for ${draft.name || "this header"}`}
          placeholder={keepsValue ? "Stored. Type to replace." : "Value"}
          type="password"
          // A stored value is never returned, so there is nothing to reveal.
          reveal={!keepsValue}
          noAutofill
          value={draft.value}
          maxLength={4096}
          onChange={(value) => onChange({ ...draft, value })}
        />
      </div>
      <Button
        type="button"
        variant="tertiary"
        size="md"
        aria-label={`Remove ${draft.name || "header"}`}
        onClick={onRemove}
      >
        <Button.LeftIcon>
          <Trash2 className="size-4" />
        </Button.LeftIcon>
      </Button>
    </div>
  );
}

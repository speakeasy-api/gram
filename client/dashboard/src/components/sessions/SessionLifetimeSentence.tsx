import { Button } from "@/components/ui/Button";
import { Input } from "@/components/ui/Input";
import { FieldError } from "@/components/ui/Field";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/Popover";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import { cn } from "@/lib/utils";
import { useRef, useState } from "react";
import {
  INACTIVITY_PRESETS,
  INACTIVITY_UNITS,
  lifetimePhrase,
  MAXIMUM_PRESETS,
  MAXIMUM_UNITS,
  unitLabel,
  type LifetimeDraft,
  type LifetimePreset,
  type LifetimeUnit,
} from "./sessionLifetime";

/**
 * "After [2 weeks] inactive and a maximum of [45 days]." Clicking a bracketed
 * word opens a small editor. Read-only renders the words as plain text.
 */
export function SessionLifetimeSentence({
  inactivity,
  maximum,
  onInactivityChange,
  onMaximumChange,
  inactivityError,
  maximumError,
  readOnly = false,
}: {
  inactivity: LifetimeDraft;
  maximum: LifetimeDraft;
  onInactivityChange: (next: LifetimeDraft) => void;
  onMaximumChange: (next: LifetimeDraft) => void;
  inactivityError?: string;
  maximumError?: string;
  readOnly?: boolean;
}): JSX.Element {
  return (
    <p className="m-0 text-sm leading-6">
      After{" "}
      <LifetimeWord
        label="Inactivity timeout"
        draft={inactivity}
        onChange={onInactivityChange}
        units={INACTIVITY_UNITS}
        presets={INACTIVITY_PRESETS}
        error={inactivityError}
        readOnly={readOnly}
      />{" "}
      inactive and a maximum of{" "}
      <LifetimeWord
        label="Maximum session length"
        draft={maximum}
        onChange={onMaximumChange}
        units={MAXIMUM_UNITS}
        presets={MAXIMUM_PRESETS}
        error={maximumError}
        readOnly={readOnly}
      />
      .
    </p>
  );
}

function LifetimeWord({
  label,
  draft,
  onChange,
  units,
  presets,
  error,
  readOnly,
}: {
  label: string;
  draft: LifetimeDraft;
  onChange: (next: LifetimeDraft) => void;
  units: readonly LifetimeUnit[];
  presets: readonly LifetimePreset[];
  error?: string;
  readOnly: boolean;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const amountRef = useRef<HTMLInputElement>(null);

  const phrase = lifetimePhrase(draft);
  if (readOnly) return <span>{phrase}</span>;

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label={`${label}: ${phrase}`}
          aria-invalid={error ? true : undefined}
          className={cn(
            "cursor-pointer border-0 bg-transparent p-0 underline decoration-dashed decoration-1 underline-offset-4",
            open ? "decoration-solid" : "hover:decoration-solid",
            error ? "text-destructive decoration-destructive" : "",
          )}
        >
          {phrase}
        </button>
      </PopoverTrigger>
      <PopoverContent
        role="dialog"
        aria-label={label}
        align="start"
        className="flex w-[272px] flex-col gap-3 p-3.5 text-sm"
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          amountRef.current?.focus();
        }}
      >
        <div className="flex items-center gap-2">
          <Input
            ref={amountRef}
            type="text"
            inputMode="decimal"
            autoComplete="off"
            aria-label="Amount"
            aria-invalid={error ? true : undefined}
            value={draft.amount}
            onChange={(amount) => onChange({ ...draft, amount })}
            className="h-9 w-16"
          />
          <Select
            value={String(draft.unit)}
            onValueChange={(unit) =>
              onChange({ ...draft, unit: Number(unit) as LifetimeUnit })
            }
          >
            <SelectTrigger aria-label="Unit" className="h-9 flex-1">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {units.map((unit) => (
                <SelectItem key={unit} value={String(unit)}>
                  {unitLabel(unit, draft.amount)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className="flex flex-wrap gap-1">
          {presets.map((preset) => {
            const selected =
              Number(draft.amount) * draft.unit === preset.amount * preset.unit;
            return (
              <Button
                key={preset.label}
                type="button"
                size="xs"
                variant={selected ? "primary" : "secondary"}
                aria-pressed={selected}
                onClick={() =>
                  onChange({ amount: String(preset.amount), unit: preset.unit })
                }
              >
                <Button.Text>{preset.label}</Button.Text>
              </Button>
            );
          })}
        </div>
        {error && <FieldError>{error}</FieldError>}
      </PopoverContent>
    </Popover>
  );
}

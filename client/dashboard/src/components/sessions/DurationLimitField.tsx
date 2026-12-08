import { FieldError } from "@/components/ui/Field";
import { Input } from "@/components/ui/Input";
import { Label } from "@/components/ui/Label";
import { SegmentedControl } from "@/components/ui/SegmentedControl";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import {
  DURATION_UNIT_OPTIONS,
  type DurationUnit,
} from "@/pages/mcp/x/tabs/settings/sections/authentication/sessionSettings";
import { useId } from "react";
import {
  draftFromSeconds,
  parseDurationLimit,
  type DurationLimitDraft,
} from "./durationLimit";

export type DurationLimitPreset = { label: string; seconds: number };

const NO_LIMIT = "none";

/**
 * One session limit: an amount and a unit, with optional quick picks. An
 * optional limit takes an empty amount as "no limit"; `noLimitLabel` names
 * that state in the empty field and in the quick picks.
 */
export function DurationLimitField({
  label,
  description,
  value,
  onChange,
  error,
  disabled = false,
  noLimitLabel,
  presets,
}: {
  label: string;
  description?: string;
  value: DurationLimitDraft;
  onChange: (next: DurationLimitDraft) => void;
  /** Why the draft can't be saved, if it can't. */
  error?: string;
  disabled?: boolean;
  /** Set for an optional limit: what an empty amount means. */
  noLimitLabel?: string;
  /** Quick picks; a "no limit" pick leads them when the limit is optional. */
  presets?: ReadonlyArray<DurationLimitPreset>;
}): JSX.Element {
  const id = useId();
  const descriptionId = description ? `${id}-description` : undefined;
  const errorId = error ? `${id}-error` : undefined;
  const describedBy =
    [descriptionId, errorId].filter(Boolean).join(" ") || undefined;

  const parsed = parseDurationLimit(value);
  const draftSeconds = parsed.ok ? parsed.seconds : null;
  let selectedPreset: string | null = null;
  if (value.amount === "") {
    selectedPreset = noLimitLabel ? NO_LIMIT : null;
  } else if (draftSeconds !== null && draftSeconds !== undefined) {
    selectedPreset =
      presets?.find((preset) => preset.seconds === draftSeconds)?.label ?? null;
  }
  const presetOptions = [
    ...(noLimitLabel ? [{ value: NO_LIMIT, label: noLimitLabel }] : []),
    ...(presets ?? []).map((preset) => ({
      value: preset.label,
      label: preset.label,
    })),
  ];

  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={`${id}-amount`}>{label}</Label>
      {presets && presets.length > 0 && (
        <SegmentedControl
          ariaLabel={`${label} quick picks`}
          value={selectedPreset}
          disabled={disabled}
          className="self-start"
          options={presetOptions}
          onChange={(choice) => {
            if (choice === NO_LIMIT) {
              onChange({ amount: "", unit: value.unit });
              return;
            }
            const preset = presets.find((p) => p.label === choice);
            if (preset) onChange(draftFromSeconds(preset.seconds));
          }}
        />
      )}
      <div className="flex flex-wrap items-center gap-2">
        <Input
          id={`${id}-amount`}
          // Text, not number: a number input reports a typo as an empty
          // value, which would read as "no limit".
          type="text"
          inputMode="decimal"
          autoComplete="off"
          placeholder={noLimitLabel}
          value={value.amount}
          onChange={(amount: string) => onChange({ ...value, amount })}
          aria-invalid={error ? true : undefined}
          aria-describedby={describedBy}
          className="w-[130px]"
          disabled={disabled}
        />
        <Select
          value={value.unit}
          onValueChange={(unit) =>
            onChange({ ...value, unit: unit as DurationUnit })
          }
          disabled={disabled}
        >
          <SelectTrigger className="w-[110px]" aria-label={`${label} unit`}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {DURATION_UNIT_OPTIONS.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                {option.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
      {description && (
        <p id={descriptionId} className="text-muted-foreground text-sm">
          {description}
        </p>
      )}
      {error && <FieldError id={errorId}>{error}</FieldError>}
    </div>
  );
}

import { MultiSelect } from "@/components/ui/MultiSelect";
import { useMemo } from "react";
import { scopeLabels } from "../model/scopePrefix";

// Enough that a typical selection shows whole before it collapses to a count.
const SCOPE_BADGE_LIMIT = 8;

/** A scope picker: offered scopes to pick, or typed ones to add. */
export function ScopeMultiSelect({
  id,
  labelId,
  options,
  value,
  onValueChange,
  placeholder,
  disabled,
  maxCount = SCOPE_BADGE_LIMIT,
}: {
  id: string;
  labelId: string;
  options: string[];
  value: string[];
  onValueChange: (values: string[]) => void;
  placeholder: string;
  disabled: boolean;
  /** Chips shown before the rest collapse to "+ N more". */
  maxCount?: number;
}): JSX.Element {
  // Typed scopes join the list so the menu shows every selection. URL scopes
  // under a shared base are labeled by what follows it; the value stays whole.
  const items = useMemo(() => {
    const labels = scopeLabels([...new Set([...options, ...value])]);
    return Array.from(labels, ([scope, label]) => ({ label, value: scope }));
  }, [options, value]);
  return (
    <MultiSelect
      id={id}
      // The trigger's built-in aria-label would otherwise hide the label.
      aria-labelledby={labelId}
      options={items}
      value={value}
      onValueChange={onValueChange}
      placeholder={placeholder}
      emptyIndicator="Type a scope to add it."
      // Scopes are case-sensitive, so the badge must not uppercase them.
      badgeClassName="m-0.5 normal-case tracking-normal"
      // Clear-all and the chevron centre on the first 24px row of chips.
      className="[--multiselect-actions-height:24px]"
      maxCount={maxCount}
      overflowAsText
      disabled={disabled}
      creatable
      caseSensitiveCreate
      hideSelectAll
    />
  );
}

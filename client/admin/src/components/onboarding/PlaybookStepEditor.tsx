import { ArrowDown, ArrowUp, X } from "lucide-react";
import type { JSX } from "react";
import type { AdminOnboardingStep } from "@gram/admin-client/models/components/adminonboardingstep";

import { Button } from "@/components/ui/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";

/**
 * The ordered top-level steps of a playbook. Cards under a group come with
 * the group, so only top-level steps are offered; the server checks that
 * every prerequisite is present and earlier.
 */
export function PlaybookStepEditor({
  steps,
  value,
  onChange,
  disabled = false,
}: {
  /** Every step the server mirrors, groups and cards. */
  steps: AdminOnboardingStep[];
  /** Selected top-level slugs in walking order. */
  value: string[];
  onChange: (next: string[]) => void;
  disabled?: boolean;
}): JSX.Element {
  const topLevel = steps.filter((step) => !step.parentSlug);
  // Stored selections may contain a normalized capture-only child. Display it
  // faithfully without offering unrelated group children as new selections.
  const bySlug = new Map(steps.map((step) => [step.slug, step]));
  const cardsOf = (slug: string) => {
    const cards = steps
      .filter((step) => step.parentSlug === slug)
      .map((step) => step.title);
    // Legacy group-only playbooks implicitly include distribution on the server.
    if (
      slug === "claude-desktop" &&
      !value.includes("claude-plugin-registration")
    ) {
      const registration = bySlug.get("claude-plugin-registration");
      if (registration) cards.unshift(registration.title);
    }
    return cards;
  };
  const available = topLevel.filter(
    (step) =>
      !value.includes(step.slug) &&
      !value.some((slug) => bySlug.get(slug)?.parentSlug === step.slug),
  );
  // Mirror captureOnlyPlaybookSteps on every edit, not just additions. Existing
  // untouched legacy groups retain their implicit distribution preview.
  const change = (next: string[]) =>
    onChange(
      next.includes("claude-plugin-registration") ||
        (value.includes("claude-desktop") &&
          !value.includes("claude-plugin-registration"))
        ? next
        : next.map((slug) =>
            slug === "claude-desktop" ? "claude-org-instructions" : slug,
          ),
    );
  const move = (index: number, delta: number) => {
    const next = [...value];
    const target = index + delta;
    if (target < 0 || target >= next.length) return;
    [next[index], next[target]] = [next[target]!, next[index]!];
    change(next);
  };

  return (
    <div className="space-y-3">
      {value.length === 0 ? (
        <p className="text-muted-foreground text-sm">No steps yet.</p>
      ) : (
        <ol className="space-y-2">
          {value.map((slug, index) => {
            const step = bySlug.get(slug);
            const cards = cardsOf(slug);
            return (
              <li
                key={slug}
                className="border-border flex items-start gap-3 rounded-md border p-2"
              >
                <span className="text-muted-foreground w-5 pt-1 text-right text-sm">
                  {index + 1}
                </span>
                <div className="min-w-0 flex-1">
                  <p className="text-sm font-medium">{step?.title ?? slug}</p>
                  {cards.length > 0 ? (
                    <p className="text-muted-foreground text-xs">
                      {cards.join(" · ")}
                    </p>
                  ) : null}
                </div>
                <div className="flex gap-1">
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={`Move ${step?.title ?? slug} up`}
                    disabled={disabled || index === 0}
                    onClick={() => move(index, -1)}
                  >
                    <ArrowUp />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={`Move ${step?.title ?? slug} down`}
                    disabled={disabled || index === value.length - 1}
                    onClick={() => move(index, 1)}
                  >
                    <ArrowDown />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={`Remove ${step?.title ?? slug}`}
                    disabled={disabled}
                    onClick={() => change(value.filter((s) => s !== slug))}
                  >
                    <X />
                  </Button>
                </div>
              </li>
            );
          })}
        </ol>
      )}
      <Select
        value=""
        onValueChange={(slug) => change([...value, slug])}
        disabled={disabled || available.length === 0}
      >
        <SelectTrigger aria-label="Add a step" className="w-72">
          <SelectValue placeholder="Add a step" />
        </SelectTrigger>
        <SelectContent>
          {available.map((step) => (
            <SelectItem key={step.slug} value={step.slug}>
              {step.title}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}

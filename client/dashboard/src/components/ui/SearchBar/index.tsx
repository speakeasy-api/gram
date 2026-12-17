import { cn } from "@/lib/utils";
import { Stack } from "@/components/ui/Stack";
import { SearchIcon, X } from "lucide-react";

// Extra attributes (`id`, `name`, `data-*`, `aria-*`) reach the <input>, the
// element a user or a test interacts with. `className` still styles the frame.
// No default `aria-label`: it would override a wrapping <label>, and the
// placeholder already serves as the fallback accessible name. An <input> has
// no content, so `children` and `dangerouslySetInnerHTML` are not accepted.
type SearchInputAttributes = Omit<
  React.ComponentPropsWithoutRef<"input">,
  | "children"
  | "dangerouslySetInnerHTML"
  | "value"
  | "onChange"
  | "onKeyDown"
  | "placeholder"
  | "className"
  | "disabled"
  | "type"
>;

export function SearchBar({
  value,
  onChange,
  placeholder = "Search",
  className,
  disabled,
  readOnly,
  ...inputProps
}: SearchInputAttributes & {
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  className?: string;
  disabled?: boolean;
}): JSX.Element {
  return (
    <Stack
      direction="horizontal"
      gap={2}
      className={cn(
        "border-border h-[42px] border px-3",
        disabled && "cursor-not-allowed opacity-50",
        className,
      )}
      align="center"
    >
      <SearchIcon className="size-4 opacity-50" />
      <input
        {...inputProps}
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={(e) => {
          // Escape clears the search, matching the × button. Only when there
          // is something to clear: stop propagation so this Escape only clears,
          // then an empty box lets the next Escape bubble (e.g. to close a
          // surrounding popover). A read-only search cannot be cleared.
          if (e.key === "Escape" && value && !readOnly) {
            e.preventDefault();
            e.stopPropagation();
            onChange("");
          }
        }}
        disabled={disabled}
        readOnly={readOnly}
        className="min-w-0 flex-1 bg-transparent outline-none disabled:cursor-not-allowed"
      />
      {value && !disabled && !readOnly && (
        <button
          onClick={() => onChange("")}
          className="opacity-50 transition-opacity hover:opacity-100"
          aria-label="Clear search"
        >
          <X className="size-4" />
        </button>
      )}
    </Stack>
  );
}

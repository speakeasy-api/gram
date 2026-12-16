import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { userSessionIssuerLabel } from "./mcp-sign-in-select.utils";

export function McpSignInSelect({
  triggerRef,
  issuers,
  value,
  onValueChange,
  disabled = false,
  ariaLabel = "MCP sign-in",
}: {
  triggerRef?: React.Ref<HTMLButtonElement>;
  issuers: UserSessionIssuer[];
  value: string;
  onValueChange: (value: string) => void;
  disabled?: boolean;
  ariaLabel?: string;
}): JSX.Element {
  const labelCounts = new Map<string, number>();
  for (const issuer of issuers) {
    const label = userSessionIssuerLabel(issuer);
    labelCounts.set(label, (labelCounts.get(label) ?? 0) + 1);
  }

  return (
    <Select value={value} onValueChange={onValueChange} disabled={disabled}>
      <SelectTrigger
        ref={triggerRef}
        aria-label={ariaLabel}
        className="w-full max-w-md"
      >
        <SelectValue placeholder="Choose an MCP sign-in" />
      </SelectTrigger>
      <SelectContent>
        {issuers.map((issuer) => {
          const label = userSessionIssuerLabel(issuer);
          const disambiguator =
            (labelCounts.get(label) ?? 0) > 1
              ? ` · ${issuer.id.slice(0, 8)}`
              : "";

          return (
            <SelectItem key={issuer.id} value={issuer.id}>
              {label}
              {disambiguator}
            </SelectItem>
          );
        })}
      </SelectContent>
    </Select>
  );
}

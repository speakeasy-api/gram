import type { JSX } from "react";
import type { AdminRegistrySecretSlot } from "@gram/admin-client/models/components/adminregistrysecretslot";
import { Badge } from "@/components/ui/badge";

type Props = {
  slots: AdminRegistrySecretSlot[];
};

// Secrets the code catalogue declares for an entry and whether each is set in
// this environment. An entry missing a required slot is hidden from the
// catalogue. Values are never shown.
export function RegistrySecretSlots({ slots }: Props): JSX.Element | null {
  if (slots.length === 0) return null;
  const missing = slots.filter((slot) => slot.required && !slot.set);
  return (
    <section aria-labelledby="registry-secret-slots" className="space-y-2">
      <h2 id="registry-secret-slots" className="text-sm font-semibold">
        Secrets
      </h2>
      {missing.length > 0 && (
        <p role="status" className="text-destructive text-sm">
          Hidden from the catalogue until{" "}
          {missing.map((slot) => slot.key).join(", ")}{" "}
          {missing.length === 1 ? "is" : "are"} set in this environment.
        </p>
      )}
      <ul className="space-y-1 text-sm">
        {slots.map((slot) => (
          <li key={slot.key} className="flex flex-wrap items-center gap-2">
            <span className="font-mono">{slot.key}</span>
            <Badge variant={slot.set ? "secondary" : "destructive"}>
              {slot.set ? "Set" : "Missing"}
            </Badge>
            {!slot.required && <Badge variant="outline">Optional</Badge>}
            <span className="text-muted-foreground">
              {slot.kind === "oauth_client" && slot.issuer
                ? `Global OAuth client for issuer ${slot.issuer}. `
                : ""}
              {slot.description}
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}

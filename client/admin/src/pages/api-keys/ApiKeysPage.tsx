import type { JSX } from "react";
import { useNavigate, useSearch } from "@tanstack/react-router";

import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";

import { IdleApiKeysPage } from "./IdleApiKeys";
import { RevokeApiKeysPage } from "./RevokeApiKeys";

// Revoke keys on demand, or review the daily idle key revocation. The tab
// lives in the address, so a link can open either. The Revoke panel stays
// mounted while hidden, so a revocation in flight, its result and the chosen
// keys survive a look at the Idle keys tab. The Idle keys panel mounts per
// visit, so a dry run is never stale; its run on demand lives in the admin
// layout.
export function ApiKeysPage(): JSX.Element {
  const search = useSearch({ from: "/api-keys" });
  const navigate = useNavigate({ from: "/api-keys" });
  const view = search.view === "idle" ? "idle" : "revoke";

  return (
    <Tabs
      value={view}
      onValueChange={(next) =>
        void navigate({
          // Keep the Revoke tab's scope and target in the address.
          search: (prev) => ({
            ...prev,
            view: next === "idle" ? "idle" : undefined,
          }),
          replace: true,
        })
      }
    >
      <div className="mx-auto w-full max-w-6xl md:px-6 md:pt-6">
        <TabsList aria-label="API keys">
          <TabsTrigger value="revoke">Revoke</TabsTrigger>
          <TabsTrigger value="idle">Idle keys</TabsTrigger>
        </TabsList>
      </div>
      <TabsContent
        value="revoke"
        forceMount
        className="data-[state=inactive]:hidden"
      >
        <RevokeApiKeysPage active={view === "revoke"} />
      </TabsContent>
      <TabsContent value="idle">
        <IdleApiKeysPage />
      </TabsContent>
    </Tabs>
  );
}

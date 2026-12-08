import { createFileRoute } from "@tanstack/react-router";

import { apiKeysSearch } from "@/pages/api-keys/apiKeysSearch";
import { ApiKeysPage } from "@/pages/api-keys/ApiKeysPage";

export const Route = createFileRoute("/api-keys")({
  component: ApiKeysPage,
  validateSearch: apiKeysSearch,
  staticData: { crumb: "Revoke API keys" },
});

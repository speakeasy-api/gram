import type { QueryClient } from "@tanstack/react-query";

import { aiProductQuery } from "@/lib/adminQueries";

// Catalog writes in flight per client, and whether any overlapped since the
// count was last zero. Answers to overlapping writes can land out of order,
// so each one rereads its product when it settles.
const catalogWrites = new WeakMap<
  QueryClient,
  { inFlight: number; overlapped: boolean }
>();

export function startCatalogWrite(queryClient: QueryClient): void {
  const writes = catalogWrites.get(queryClient) ?? {
    inFlight: 0,
    overlapped: false,
  };
  writes.inFlight += 1;
  if (writes.inFlight > 1) writes.overlapped = true;
  catalogWrites.set(queryClient, writes);
}

export function finishCatalogWrite(
  queryClient: QueryClient,
  productId: string | undefined,
): void {
  const writes = catalogWrites.get(queryClient);
  if (!writes) return;
  if (writes.overlapped && productId) {
    void queryClient.invalidateQueries({
      queryKey: aiProductQuery(productId).queryKey,
    });
  }
  writes.inFlight = Math.max(0, writes.inFlight - 1);
  if (writes.inFlight === 0) writes.overlapped = false;
}

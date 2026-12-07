import { z } from "zod";

import { capQuery } from "./aiProductsSearch";

// The queue's filters live in the address so a candidate page can carry them
// back. A filter at its default is absent: no status means pending.
const searchSchema = z.object({
  status: z
    .enum(["approved", "dismissed", "customer_specific"])
    .optional()
    .catch(undefined),
  q: z.string().min(1).transform(capQuery).optional().catch(undefined),
});

export type CandidatesSearch = z.infer<typeof searchSchema>;

export function candidatesSearch(
  search: Record<string, unknown>,
): CandidatesSearch {
  return searchSchema.parse(search);
}

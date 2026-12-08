// Mirrors the server's ID rule: ^[a-z0-9][a-z0-9-]{0,63}$.
export const MAX_AI_PRODUCT_ID_LENGTH = 64;

// A readable catalog ID for a name: lowercase, accents dropped, every run of
// other characters made one hyphen, no hyphen at either end. Empty when the
// name has no letters or digits to keep.
export function aiProductIdFromName(name: string): string {
  return name
    .normalize("NFKD")
    .replace(/\p{M}/gu, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, MAX_AI_PRODUCT_ID_LENGTH)
    .replace(/-+$/, "");
}

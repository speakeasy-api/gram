/**
 * Shortens a value from the middle, so the start and the end stay visible.
 * Client IDs of one provider often share a prefix or a suffix, and the part
 * that tells them apart may be at either end.
 */
export function middleTruncate(value: string, max = 32): string {
  if (value.length <= max) return value;
  const keep = max - 1;
  const head = Math.ceil(keep / 2);
  const tail = keep - head;
  return `${value.slice(0, head)}…${value.slice(value.length - tail)}`;
}

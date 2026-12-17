/**
 * Returns a shallow copy of `props` without `keys`.
 *
 * Shared components that forward extra attributes use it to drop the ones a
 * caller must not replace, such as the id and state Radix puts on a trigger.
 * Omitting them from the prop type is not enough on its own: TypeScript does
 * not check hyphenated JSX attributes (`aria-*`, `data-*`) against a
 * component's props, so a caller can still pass them.
 */
export function omitProps<T extends object>(
  props: T,
  keys: readonly string[],
): T {
  const result = { ...props } as Record<string, unknown>;
  for (const key of keys) {
    delete result[key];
  }
  return result as T;
}

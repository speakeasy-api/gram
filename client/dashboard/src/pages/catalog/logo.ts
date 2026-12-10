export type CatalogLogoServer = {
  registrySpecifier: string;
  iconUrl?: string;
  meta?: Record<string, unknown>;
};

/**
 * The curated catalog icon for the theme (dark falls back to the default
 * icon), then the server's own icon. Catalogue entries ship their light and
 * dark icons as icon.svg and icon-dark.svg.
 */
export function resolveCatalogLogo(
  server: CatalogLogoServer,
  theme: "light" | "dark",
): { src: string | undefined } {
  const icons = server.meta?.["com.speakeasy.ai/icons"];
  const src = (variant: string): string | undefined => {
    if (!icons || typeof icons !== "object") return undefined;
    const icon = (icons as Record<string, unknown>)[variant];
    if (!icon || typeof icon !== "object" || !("src" in icon)) return undefined;
    return typeof icon.src === "string" && icon.src.trim()
      ? icon.src
      : undefined;
  };
  return {
    src:
      (theme === "dark" ? src("dark") : undefined) ??
      src("default") ??
      server.iconUrl,
  };
}

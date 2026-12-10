import { useIsDarkTheme } from "@/lib/theme";
import { resolveCatalogLogo, type CatalogLogoServer } from "./logo";
import type { ReactNode } from "react";

export function CatalogLogo({
  server,
  alt = "",
  className,
  fallback = null,
}: {
  server: CatalogLogoServer;
  alt?: string;
  className?: string;
  fallback?: ReactNode;
}): JSX.Element {
  const logo = resolveCatalogLogo(server, useIsDarkTheme() ? "dark" : "light");
  return logo.src ? (
    <img src={logo.src} alt={alt} className={className} />
  ) : (
    <>{fallback}</>
  );
}

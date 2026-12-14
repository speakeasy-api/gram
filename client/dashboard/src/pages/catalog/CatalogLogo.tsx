import { useIsDarkTheme } from "@/lib/theme";
import { resolveCatalogLogo, type CatalogLogoServer } from "./logo";
import { useState, type ReactNode } from "react";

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
  const src = logo.src?.trim();
  if (!src) return <>{fallback}</>;

  const serverSrc = server.iconUrl?.trim();
  let imageFallback = fallback;
  if (serverSrc && serverSrc !== src) {
    imageFallback = (
      <CatalogLogoImage
        key={serverSrc}
        src={serverSrc}
        alt={alt}
        className={className}
        fallback={fallback}
      />
    );
  }

  return (
    <CatalogLogoImage
      key={src}
      src={src}
      alt={alt}
      className={className}
      fallback={imageFallback}
    />
  );
}

// Key each attempt by URL so image failures don't stick across source changes.
function CatalogLogoImage({
  src,
  alt,
  className,
  fallback,
}: {
  src: string;
  alt: string;
  className?: string;
  fallback: ReactNode;
}): JSX.Element {
  const [failed, setFailed] = useState(false);
  if (failed) return <>{fallback}</>;

  return (
    <img
      src={src}
      alt={alt}
      className={className}
      onError={() => setFailed(true)}
    />
  );
}

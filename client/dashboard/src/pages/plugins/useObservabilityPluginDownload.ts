import { useFetcher } from "@/contexts/Fetcher";
import { responseErrorMessage } from "@/lib/api-error";
import { filenameFromContentDisposition } from "@/lib/download";
import type { Platform } from "@gram/client/models/operations/downloadobservabilityplugin.js";
import { useState } from "react";
import { toast } from "sonner";

const DOWNLOAD_FAILED = "Failed to download observability plugin";

/**
 * The toast for a refused download from the Plugins page's observability card.
 * The server's reason wins when it sent one: a project with observability
 * turned off, for example, is refused with a message saying how to turn it
 * back on. Only org admins see that card, so a 403 there is not a missing role
 * (a support session, for example) and the server's reason says what is wrong.
 */
export async function observabilityCardDownloadErrorMessage(
  response: Response,
): Promise<string> {
  return (await responseErrorMessage(response)) ?? DOWNLOAD_FAILED;
}

/**
 * The toast for a refused download from an install dialog, which non-admins
 * can open too: a 403 there means the viewer is not an org admin.
 */
export async function observabilityDownloadErrorMessage(
  response: Response,
): Promise<string> {
  if (response.status === 403) {
    return "Downloading the observability plugin requires an org admin.";
  }
  return observabilityCardDownloadErrorMessage(response);
}

/**
 * Downloads the server-generated observability plugin ZIP. Platforms
 * differ only in the `platform` query value and the fallback filename.
 */
export function useObservabilityPluginDownload(
  platform: Platform,
  fallbackName: string,
): { isDownloading: boolean; download: () => Promise<void> } {
  const { fetch: authFetch } = useFetcher();
  const [isDownloading, setIsDownloading] = useState(false);

  const download = async () => {
    setIsDownloading(true);
    try {
      const resp = await authFetch(
        `/rpc/plugins.downloadObservabilityPlugin?platform=${platform}`,
        {},
      );
      if (!resp.ok) {
        toast.error(await observabilityDownloadErrorMessage(resp));
        return;
      }
      const blob = await resp.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = filenameFromContentDisposition(
        resp.headers.get("Content-Disposition"),
        fallbackName,
      );
      a.click();
      // Revoke on the next task: some browsers kick the blob download off
      // asynchronously and a same-task revoke aborts it.
      setTimeout(() => URL.revokeObjectURL(url), 0);
    } catch (err) {
      toast.error(DOWNLOAD_FAILED);
      console.error("observability plugin download failed", err);
    } finally {
      setIsDownloading(false);
    }
  };

  return { isDownloading, download };
}

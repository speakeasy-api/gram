import { Button } from "@/components/ui/Button";
import { useSdkClient } from "@/contexts/Sdk";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { buildSkillVersionFileQuery } from "@gram/client/react-query/skillVersionFile.core.js";
import { useQueryClient } from "@tanstack/react-query";
import { Download } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import {
  buildSkillArchive,
  bytesFromContent,
  saveBytes,
  SKILL_MANIFEST_PATH,
} from "./skill-files";
import { useViewedSkillVersion } from "./use-viewed-skill-version";

/**
 * Downloads a whole skill version: a ZIP of SKILL.md and its supporting
 * files, or SKILL.md alone when the version has no other files.
 *
 * It downloads the version on screen: the one picked on the Content tab, or
 * the current version everywhere else.
 */
export function SkillDownloadButton({
  skillId,
  skillName,
  currentVersion,
}: {
  skillId: string;
  skillName: string;
  currentVersion: SkillVersion;
}): JSX.Element {
  const client = useSdkClient();
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  // Undefined while a linked version is still being looked up.
  const { viewedVersion } = useViewedSkillVersion(skillId, currentVersion);

  const download = async (): Promise<void> => {
    if (!viewedVersion) return;
    const { id: versionId, content: manifest, files } = viewedVersion;
    if (files.length === 0) {
      saveBytes(
        SKILL_MANIFEST_PATH,
        new TextEncoder().encode(manifest),
        "text/markdown",
      );
      return;
    }
    setBusy(true);
    try {
      const loaded = await Promise.all(
        files.map(async (file) => {
          const stored = await queryClient.fetchQuery({
            ...buildSkillVersionFileQuery(client, {
              skillId,
              versionId,
              path: file.path,
            }),
            // A version's files never change.
            staleTime: Infinity,
          });
          return { path: file.path, bytes: bytesFromContent(stored.content) };
        }),
      );
      saveBytes(
        `${skillName}.zip`,
        buildSkillArchive(skillName, manifest, loaded),
        "application/zip",
      );
    } catch {
      toast.error("Unable to download this skill. Try again.");
    } finally {
      setBusy(false);
    }
  };

  const label = busy ? "Preparing download…" : "Download skill";
  return (
    <Button
      size="sm"
      variant="secondary"
      disabled={busy || !viewedVersion}
      onClick={() => void download()}
    >
      <Button.LeftIcon>
        <Download />
      </Button.LeftIcon>
      <Button.Text>{label}</Button.Text>
    </Button>
  );
}

import { HighlightProvider } from "@/components/diffs/provider";
import { useIsMobile } from "@/hooks/use-mobile";
import type {
  DiffLineAnnotation,
  FileDiffOptions,
  ThemeTypes,
} from "@pierre/diffs";
import { MultiFileDiff, PatchDiff } from "@pierre/diffs/react";
import { useConfig as useMoonshineConfig } from "@/components/ui/hooks/useConfig";
import type { ReactNode } from "react";

export type SkillTextDiffProps<Annotation> = {
  oldContent: string;
  newContent: string;
  oldLabel: string;
  newLabel: string;
  lineAnnotations?: DiffLineAnnotation<Annotation>[];
  renderAnnotation?: (annotation: DiffLineAnnotation<Annotation>) => ReactNode;
  /** Highlighting language. SKILL.md is Markdown; supporting files vary. */
  lang?: string;
};

function useDiffOptions<Annotation>(
  annotated: boolean,
): FileDiffOptions<Annotation> {
  const isMobile = useIsMobile();
  const { theme } = useMoonshineConfig();
  let themeType: ThemeTypes = "system";
  if (theme === "light") themeType = "light";
  if (theme === "dark") themeType = "dark";

  return {
    theme: { dark: "pierre-dark", light: "pierre-light" },
    themeType,
    // Review comments need the full width of a line, so annotated diffs stay
    // unified rather than splitting into two narrow columns.
    diffStyle: isMobile || annotated ? "unified" : "split",
    // A manifest is prose, so wrap long lines rather than scrolling sideways.
    // Wrapping also sizes annotations to the visible column instead of the
    // widest line, which keeps a review comment fully readable.
    overflow: "wrap",
    disableFileHeader: false,
    disableLineNumbers: false,
  };
}

export default function SkillTextDiff<Annotation = undefined>({
  oldContent,
  newContent,
  oldLabel,
  newLabel,
  lineAnnotations,
  renderAnnotation,
  lang = "markdown",
}: SkillTextDiffProps<Annotation>): JSX.Element {
  const options = useDiffOptions<Annotation>(lineAnnotations != null);

  return (
    <HighlightProvider langs={[lang]}>
      {/* The diff paints its own square-cornered surface, so it is clipped to
          the rounded border rather than allowed to cut through it. */}
      <div className="overflow-hidden border">
        <MultiFileDiff
          oldFile={{ name: oldLabel, contents: oldContent, lang }}
          newFile={{ name: newLabel, contents: newContent, lang }}
          options={options}
          lineAnnotations={lineAnnotations}
          renderAnnotation={renderAnnotation}
        />
      </div>
    </HighlightProvider>
  );
}

export type SkillPatchDiffProps = {
  /** A single-file unified diff, headers included. */
  patch: string;
  /** Highlighting language for the file the patch edits. */
  lang: string;
};

/**
 * Renders a stored single-file patch, for a change whose whole file is not
 * loaded: the patch carries the edited lines with their context.
 */
export function SkillPatchDiff({
  patch,
  lang,
}: SkillPatchDiffProps): JSX.Element {
  const options = useDiffOptions<undefined>(true);

  return (
    <HighlightProvider langs={[lang]}>
      <div className="overflow-hidden border">
        <PatchDiff patch={patch} options={options} />
      </div>
    </HighlightProvider>
  );
}

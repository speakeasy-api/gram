import { HighlightProvider } from "@/components/diffs/provider";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/ToggleGroup";
import { useConfig } from "@/components/ui/hooks/useConfig";
import { File } from "@pierre/diffs/react";
import { Code, Eye } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";

/** A text file's source with line numbers and syntax highlighting. */
export function SkillCodeView({
  path,
  text,
  lang,
}: {
  path: string;
  text: string;
  /** Highlighting language, from `languageForPath`. */
  lang: string;
}): JSX.Element {
  const { theme } = useConfig();
  // React StrictMode mounts the viewer twice. The second mount finds the
  // emptied <pre> of the first, takes it for server-rendered code, and never
  // paints. Starting collapsed and opening after mount forces a real render.
  const [mounted, setMounted] = useState(false);
  useEffect(() => setMounted(true), []);
  return (
    <HighlightProvider langs={[lang]}>
      {/* No frame: the pane around it is already the viewer. */}
      <div className="overflow-hidden" data-testid="skill-code-view">
        <File
          file={{ name: path, contents: text, lang }}
          options={{
            theme: { dark: "pierre-dark", light: "pierre-light" },
            themeType: theme,
            overflow: "scroll",
            collapsed: !mounted,
            // The viewer above already names the file.
            disableFileHeader: true,
            disableLineNumbers: false,
          }}
        />
      </div>
    </HighlightProvider>
  );
}

export type MarkdownViewMode = "rendered" | "source";

/** Switches a Markdown file between its rendered form and its source. */
export function MarkdownViewToggle({
  value,
  onChange,
}: {
  value: MarkdownViewMode;
  onChange: (value: MarkdownViewMode) => void;
}): JSX.Element {
  return (
    <ToggleGroup
      type="single"
      variant="outline"
      size="sm"
      value={value}
      onValueChange={(next) => {
        if (next === "rendered" || next === "source") onChange(next);
      }}
    >
      <ToggleGroupItem
        value="rendered"
        aria-label="Rendered view"
        title="Rendered view"
        className="px-3"
      >
        <Eye className="size-4" />
      </ToggleGroupItem>
      <ToggleGroupItem
        value="source"
        aria-label="Source view"
        title="Source view"
        className="px-3"
      >
        <Code className="size-4" />
      </ToggleGroupItem>
    </ToggleGroup>
  );
}

/**
 * The controls of the open file, laid over the top-right corner of its
 * content so the content keeps the full height of the pane.
 */
export function SkillFileToolbar({
  children,
}: {
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="bg-background/90 absolute top-2 right-2 z-10 flex items-center gap-1 pl-2">
      {children}
    </div>
  );
}

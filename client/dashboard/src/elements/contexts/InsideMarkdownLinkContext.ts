import { createContext } from "react";

/**
 * True inside a rendered markdown link. `<MarkdownImage />` reads it so a
 * linked image (`[![alt](src)](href)`) does not nest a second anchor.
 */
export const InsideMarkdownLinkContext = createContext(false);

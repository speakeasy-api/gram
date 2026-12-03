import type { Check } from "@/lib/authz.gen";
import { createContext } from "react";

/** The check a viewer lacks when they may read a policy but not change it.
 *  Null means the editor is editable. Step navigation stays live either way. */
export const PolicyReadOnlyContext = createContext<Check | null>(null);

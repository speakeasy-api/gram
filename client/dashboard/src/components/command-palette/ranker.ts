/** Pure fuzzy ranking for command palette candidates. */
import type { LauncherCandidate, Verb } from "./candidates/types";

/** Candidates below this fuzzy score are dropped entirely. */
export const MIN_FUZZY = 0.15;
/**
 * Filler words stripped from the query before matching. The launcher's list
 * plus dashboard filler that would otherwise crowd out identifiers. "mcp" is
 * deliberately absent: it distinguishes MCP rows from plugins.
 */
export const STOP_WORDS: ReadonlySet<string> = new Set([
  "the",
  "a",
  "an",
  "i",
  "my",
  "me",
  "to",
  "of",
  "that",
  "just",
  "please",
  "open",
  "launch",
  "run",
  "go",
  "show",
  "find",
  "get",
  "up",
  "it",
  "ve",
  "s",
  "d",
  "ll",
  "re",
  "m",
  "in",
  "on",
  "from",
  "for",
  "with",
  "all",
  "every",
  "everything",
  "any",
  "and",
  "was",
  "were",
  "been",
  "have",
  "had",
  "ive",
  "did",
  "about",
  "at",
  "page",
  "pages",
  "site",
  "sites",
  "stuff",
  "thing",
  "things",
  "read",
  "looked",
  "saw",
  "some",
  "those",
  "these",
  "them",
  "this",
  // Dashboard filler.
  "server",
  "turn",
  "set",
  "switch",
]);

// Combining marks on a Latin base letter ("ë" → "e"). Marks on other scripts
// are letters in their own right (Cyrillic "й" is "и" + breve) and stay.
const LATIN_MARKS_RE = /(?<=\p{Script=Latin})\p{M}+/gu;

/**
 * Lowercase, fold Latin accents, split on anything that is not a letter,
 * combining mark or digit in any script, drop empties. Unicode-aware so a
 * Cyrillic or CJK title tokenises to its words rather than to nothing, and
 * marks that survive folding (Devanagari vowel signs, Arabic harakat) stay
 * attached to their word instead of splitting it.
 */
export function tokens(text: string): string[] {
  return text
    .normalize("NFD")
    .replace(LATIN_MARKS_RE, "")
    .normalize("NFC")
    .toLowerCase()
    .split(/[^\p{L}\p{M}\p{N}]+/u)
    .filter((token) => token.length > 0);
}

const EXACT = 1.0;
const PREFIX_BASE = 0.8;
const PREFIX_LENGTH_WEIGHT = 0.15;
const INITIALS = 0.7;
const CONTAINS = 0.55;
const SUBSEQUENCE_BASE = 0.2;
const SUBSEQUENCE_CONTIGUITY_WEIGHT = 0.2;
const UNMATCHED_PENALTY = 0.5;
const SHORT_TITLE_BONUS = 0.02;
const SHORT_TITLE_LENGTH = 40;
// A keyword that is the whole multi-word query outranks the same words
// matched separately.
const WHOLE_KEYWORD_BONUS = 0.05;
// A multi-word query that is a candidate's title or keyword, stop words
// included, names that candidate. Stop-word filtering would otherwise tie it
// with names that differ only in stop words ("acme" and "acme-server"), and a
// shorter title would then win. The bonus is scaled by how much of the query
// the name covers, so the full name outranks a shorter one that leaves its
// remaining words to filler ("open acme-server" against "acme").
const EXACT_NAME_BONUS = 0.03;

/**
 * Bonus for the candidate name the query spells out: the title or a keyword
 * whose tokens appear as one contiguous run of the query with only stop words
 * around it, weighted by the share of the query the run covers.
 */
function exactNameBonus(
  all: string[],
  c: Pick<LauncherCandidate, "title" | "keywords">,
): number {
  if (all.length < 2) return 0;
  let best = 0;
  for (const name of [c.title, ...c.keywords]) {
    const run = tokens(name);
    if (run.length === 0 || run.length > all.length) continue;
    for (let start = 0; start + run.length <= all.length; start++) {
      if (!run.every((token, i) => all[start + i] === token)) continue;
      const rest = [...all.slice(0, start), ...all.slice(start + run.length)];
      if (rest.every((token) => STOP_WORDS.has(token))) {
        best = Math.max(best, (EXACT_NAME_BONUS * run.length) / all.length);
      }
    }
  }
  return best;
}

/**
 * Fraction of adjacent matched positions when `token` is matched greedily as
 * a subsequence of `haystack`, or `null` when it is not a subsequence.
 */
function subsequenceContiguity(token: string, haystack: string): number | null {
  let previous = -1;
  let adjacent = 0;
  for (let i = 0; i < token.length; i++) {
    const position = haystack.indexOf(token.charAt(i), previous + 1);
    if (position === -1) return null;
    if (previous !== -1 && position === previous + 1) adjacent++;
    previous = position;
  }
  return token.length > 1 ? adjacent / (token.length - 1) : 1;
}

interface CandidateTerms {
  terms: string[];
  joinedTitle: string;
  initials: string;
}

// Ranks a section shortcut just below the resource it opens on equal
// matches: more than the short-title bonus, less than a whole-keyword match.
export const SHORTCUT_RANK_OFFSET = -0.03;

function candidateTerms(
  c: Pick<LauncherCandidate, "title" | "keywords">,
): CandidateTerms {
  const titleTokens = tokens(c.title);
  return {
    terms: [...titleTokens, ...tokens(c.keywords.join(" "))],
    joinedTitle: titleTokens.join(""),
    initials: titleTokens.map((t) => t.charAt(0)).join(""),
  };
}

/** Best tier score for one query token, or 0 when nothing matches. */
function tokenScore(
  token: string,
  { terms, joinedTitle, initials }: CandidateTerms,
): number {
  let best = 0;
  for (const term of terms) {
    if (term === token) return EXACT;
    if (term.startsWith(token)) {
      best = Math.max(
        best,
        PREFIX_BASE + (PREFIX_LENGTH_WEIGHT * token.length) / term.length,
      );
    } else if (term.includes(token)) {
      best = Math.max(best, CONTAINS);
    }
  }
  if (token.length >= 2 && initials.startsWith(token)) {
    best = Math.max(best, INITIALS);
  }
  if (best === 0 && token.length >= 3) {
    const contiguity = subsequenceContiguity(token, joinedTitle);
    if (contiguity !== null) {
      best = SUBSEQUENCE_BASE + SUBSEQUENCE_CONTIGUITY_WEIGHT * contiguity;
    }
  }
  return best;
}

/**
 * Fuzzy match of `query` against a candidate's title and keywords. An empty
 * query, or one where no token matches at all, scores 0. See the design
 * spec's "Fuzzy prefilter" for the tiers.
 */
export function fuzzyScore(
  query: string,
  c: Pick<LauncherCandidate, "title" | "keywords" | "rankOffset">,
): number {
  const all = tokens(query);
  if (all.length === 0) return 0;
  const meaningful = all.filter((token) => !STOP_WORDS.has(token));
  const queryTokens = meaningful.length > 0 ? meaningful : all;

  const terms = candidateTerms(c);
  let total = 0;
  let unmatched = false;
  for (const token of queryTokens) {
    const score = tokenScore(token, terms);
    if (score === 0) unmatched = true;
    total += score;
  }
  if (total === 0) return 0;

  let score = total / queryTokens.length;
  if (unmatched) score *= UNMATCHED_PENALTY;
  score +=
    SHORT_TITLE_BONUS * Math.max(0, 1 - c.title.length / SHORT_TITLE_LENGTH);
  const phrase = queryTokens.join(" ");
  if (
    queryTokens.length > 1 &&
    c.keywords.some(
      (keyword) =>
        tokens(keyword)
          .filter((token) => !STOP_WORDS.has(token))
          .join(" ") === phrase,
    )
  ) {
    score += WHOLE_KEYWORD_BONUS;
  }
  score += exactNameBonus(all, c);
  return score + (c.rankOffset ?? 0);
}

interface Prefiltered {
  /** Shadow AI shortcuts, exact-page fuzzy prefix, detection identities, then fuzzy. */
  all: Array<{ candidate: LauncherCandidate; fuzzy: number }>;
}

// Only these page actions need precedence over exact detection identities.
// Other pages retain ordinary fuzzy ranking against named resources.
const SHADOW_AI_PAGE_IDS: ReadonlySet<string> = new Set([
  "action:nav-page-shadow-mcp",
  "action:nav-page-shadow-mcp?tab=ai",
  "action:nav-page-shadow-mcp?tab=targets",
]);

function compareTitle(a: LauncherCandidate, b: LauncherCandidate): number {
  return a.title.localeCompare(b.title);
}

/** Match Go's strings.ToLower for detection identity without changing fuzzy folding.
 * Per-codepoint casing avoids contextual Greek final sigma; dotted capital I is
 * the only Unicode lowercase expansion in JavaScript and maps simply to i in Go.
 */
function detectionLower(text: string): string {
  return Array.from(text, (character) =>
    character === "İ" ? "i" : character.toLowerCase(),
  ).join("");
}

export function prefilter(
  query: string,
  candidates: LauncherCandidate[],
  opts: { minFuzzy?: number } = {},
): Prefiltered {
  const minFuzzy = opts.minFuzzy ?? MIN_FUZZY;
  const rawQuery = query.trim();
  const pageQuery = rawQuery.toLowerCase();
  const detectionQuery = detectionLower(rawQuery);
  const rows = candidates
    .map((candidate) => {
      let exactTier = 0;
      if (rawQuery.length > 0) {
        if (candidate.kind === "page" && SHADOW_AI_PAGE_IDS.has(candidate.id)) {
          if (candidate.title.toLowerCase() === pageQuery) exactTier = 6;
          else if (
            candidate.keywords.some(
              (alias) => alias.toLowerCase() === pageQuery,
            )
          )
            exactTier = 5;
        } else if (candidate.kind === "ai_detection") {
          // Preserve punctuation-only IDs/names that token matching cannot represent.
          const rawId = candidate.id.split(":").slice(2).join(":");
          if (detectionLower(rawId) === detectionQuery) exactTier = 2;
          else if (detectionLower(candidate.title) === detectionQuery)
            exactTier = 1;
        }
      }
      const fuzzy = Math.max(
        fuzzyScore(query, candidate),
        rawQuery.length > 0 &&
          candidate.kind === "ai_detection" &&
          candidate.aiDetectionSearchQuery === rawQuery
          ? MIN_FUZZY
          : 0,
      );
      return {
        candidate,
        exactTier,
        matchScore: fuzzy,
        fuzzy: exactTier > 0 ? Math.max(EXACT, fuzzy) : fuzzy,
      };
    })
    .filter((row) => row.fuzzy >= minFuzzy);
  // Protect the whole ordinary fuzzy prefix through exact page titles, not
  // just the pages: otherwise page > detection > resource > page is a cycle.
  // This leaves page/resource order unchanged while late detections stay below
  // exact page titles. Shadow AI shortcut tiers remain explicit exceptions.
  const exactPageFloor = Math.min(
    ...rows
      .filter(
        ({ candidate }) =>
          candidate.kind === "page" &&
          candidate.title.toLowerCase() === pageQuery,
      )
      .map((row) => row.matchScore),
  );
  const all = rows
    .map((row) => ({
      ...row,
      exactTier:
        row.candidate.kind !== "ai_detection" &&
        row.matchScore >= exactPageFloor
          ? Math.max(4, row.exactTier)
          : row.exactTier,
    }))
    .sort(
      (a, b) =>
        b.exactTier - a.exactTier ||
        b.matchScore - a.matchScore ||
        compareTitle(a.candidate, b.candidate),
    );
  return { all };
}

export interface RankedRow {
  candidate: LauncherCandidate;
  score: number;
  fuzzy: number;
  verb: Verb;
  targetP: number;
}

export function rank(pre: Prefiltered): RankedRow[] {
  return pre.all.map(({ candidate, fuzzy }) => ({
    candidate,
    score: fuzzy,
    fuzzy,
    verb: "open",
    targetP: 0,
  }));
}

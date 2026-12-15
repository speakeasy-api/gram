// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  MIN_FUZZY,
  STOP_WORDS,
  fuzzyScore,
  prefilter,
  rank,
  tokens,
} from "./ranker";
import type { LauncherCandidate } from "./candidates/types";

function candidate(
  title: string,
  overrides: Partial<LauncherCandidate> = {},
): LauncherCandidate {
  return {
    id: `id:${title}`,
    kind: "page",
    title,
    detail: "Page",
    keywords: [],
    verbs: ["open"],
    group: "Pages",
    run: () => undefined,
    ...overrides,
  };
}

function ids(rows: Array<{ candidate: LauncherCandidate }>): string[] {
  return rows.map((row) => row.candidate.id);
}

function titleBonus(title: string): number {
  return 0.02 * Math.max(0, 1 - title.length / 40);
}

describe("tokens", () => {
  it("lowercases, splits on non-alphanumerics and drops empties", () => {
    expect(tokens("  Slack-MCP (disabled)! ")).toEqual([
      "slack",
      "mcp",
      "disabled",
    ]);
    expect(tokens("")).toEqual([]);
  });

  it("keeps non-ASCII letters as tokens and folds accents", () => {
    expect(tokens("Тестовый помощник")).toEqual(["тестовый", "помощник"]);
    expect(tokens("通知 サーバー")).toEqual(["通知", "サーバー"]);
    expect(tokens("Zoë's Café")).toEqual(["zoe", "s", "cafe"]);
  });

  it("folds a decomposed Latin accent the same as a composed one", () => {
    expect(tokens("Zoe\u0308's Cafe\u0301")).toEqual(["zoe", "s", "cafe"]);
  });

  // Vowel signs in Devanagari are combining marks with no composed form, so
  // they must count as word characters or every word splits at each one.
  it("keeps combining marks on non-Latin scripts inside their word", () => {
    expect(tokens("हिन्दी सर्वर")).toEqual(["हिन्दी", "सर्वर"]);
    expect(tokens("हिन्दी".normalize("NFD"))).toEqual(["हिन्दी"]);
  });
});

describe("STOP_WORDS", () => {
  it("includes the launcher fillers plus dashboard fillers, but not mcp", () => {
    for (const word of ["open", "the", "server", "turn", "set", "switch"]) {
      expect(STOP_WORDS.has(word)).toBe(true);
    }
    expect(STOP_WORDS.has("mcp")).toBe(false);
  });
});

describe("fuzzyScore", () => {
  const slackMcp = candidate("Slack MCP");

  it("strips stop words so 'open the slack mcp' keeps slack and mcp", () => {
    const stripped = fuzzyScore("open the slack mcp", slackMcp);
    // Both tokens match exactly; nothing is left unmatched. The title covers
    // half the typed query, so it gets half the exact-name bonus.
    expect(stripped).toBeCloseTo(1 + titleBonus("Slack MCP") + 0.015, 10);
    expect(fuzzyScore("slack mcp", slackMcp)).toBeCloseTo(
      1 + titleBonus("Slack MCP") + 0.03,
      10,
    );
  });

  it("falls back to every token when only stop words were typed", () => {
    expect(fuzzyScore("open", candidate("Open Requests"))).toBeGreaterThan(0.9);
  });

  it("returns 0 for an empty query", () => {
    expect(fuzzyScore("", slackMcp)).toBe(0);
    expect(fuzzyScore("   ", slackMcp)).toBe(0);
  });

  it("matches titles written in non-Latin scripts", () => {
    const cyrillic = candidate("Тестовый помощник", {
      keywords: ["assistant", "id-1"],
    });
    expect(fuzzyScore("тест", cyrillic)).toBeGreaterThan(0.8);
    expect(fuzzyScore("помощник", cyrillic)).toBeGreaterThan(0.9);
    expect(fuzzyScore("通知", candidate("通知 サーバー"))).toBeGreaterThan(0.9);
    // Accents fold on both sides, so "zoe" and "zoë" both find "Zoë".
    expect(fuzzyScore("zoe", candidate("Zoë"))).toBeGreaterThan(0.9);
    expect(fuzzyScore("zoë", candidate("Zoe"))).toBeGreaterThan(0.9);
  });

  it("does not treat mcp as filler", () => {
    expect(fuzzyScore("mcp", slackMcp)).toBeGreaterThan(0.9);
    expect(fuzzyScore("mcp", candidate("Slack Plugin"))).toBe(0);
  });

  it("orders exact > prefix > contains > subsequence", () => {
    const exact = fuzzyScore("slack", candidate("Slack"));
    const prefix = fuzzyScore("slack", candidate("Slackbot"));
    const contains = fuzzyScore("slack", candidate("Myslackthing"));
    const subsequence = fuzzyScore(
      "slack",
      candidate("Sales Lookup Access Key"),
    );
    expect(exact).toBeGreaterThan(prefix);
    expect(prefix).toBeGreaterThan(contains);
    expect(contains).toBeGreaterThan(subsequence);
    expect(subsequence).toBeGreaterThan(0);
    expect(fuzzyScore("slack", candidate("Jira"))).toBe(0);
  });

  it("matches title initials for tokens of two or more characters", () => {
    expect(fuzzyScore("sm", slackMcp)).toBeCloseTo(
      0.7 + titleBonus("Slack MCP"),
      10,
    );
  });

  it("matches keywords as terms", () => {
    expect(
      fuzzyScore("slk", candidate("Slack MCP", { keywords: ["slk"] })),
    ).toBeCloseTo(1 + titleBonus("Slack MCP"), 10);
  });

  it("prefers the name the full query spells out, stop words included", () => {
    const full = candidate("Long exact provider title", {
      keywords: ["acme server"],
    });
    const collapsed = candidate("Acme", { keywords: ["acme"] });
    // Only "acme" survives stop-word filtering, and the shorter title would
    // otherwise win.
    expect(fuzzyScore("acme server", full)).toBeGreaterThan(
      fuzzyScore("acme server", collapsed),
    );
    // Without stop words in the query, the exact name beats one that matches
    // only once its own stop words are dropped.
    const exact = candidate("Page", { keywords: ["acme hosts"] });
    const withStopWord = candidate("Page", { keywords: ["acme server hosts"] });
    expect(fuzzyScore("acme hosts", exact)).toBeGreaterThan(
      fuzzyScore("acme hosts", withStopWord),
    );
    // Leading filler does not hide the name it surrounds.
    expect(fuzzyScore("open acme server hosts", withStopWord)).toBeGreaterThan(
      fuzzyScore("open acme server hosts", exact),
    );
  });

  it("prefers a keyword that is the whole multi-word query", () => {
    const whole = candidate("Page", { keywords: ["mcp authentication"] });
    const split = candidate("Page", { keywords: ["mcp", "authentication"] });
    expect(fuzzyScore("mcp authentication", whole)).toBeGreaterThan(
      fuzzyScore("mcp authentication", split),
    );
  });

  it("ignores stop words when matching a whole keyword", () => {
    const whole = candidate("Page", { keywords: ["authentication provider"] });
    const split = candidate("Page", {
      keywords: ["authentication", "provider"],
    });
    expect(fuzzyScore("open authentication provider", whole)).toBeGreaterThan(
      fuzzyScore("open authentication provider", split),
    );
  });

  it("halves the score when a token is unmatched", () => {
    const matched = fuzzyScore("slack", candidate("Slack"));
    const withUnmatched = fuzzyScore("slack zzzz", candidate("Slack"));
    expect(matched).toBeCloseTo(1 + titleBonus("Slack"), 10);
    // mean(1, 0) = 0.5, halved = 0.25, plus the title bonus.
    expect(withUnmatched).toBeCloseTo(0.25 + titleBonus("Slack"), 10);
  });

  it("prefers shorter titles when the match is otherwise equal", () => {
    const short = candidate("Slack");
    const long = candidate("Alpha Slack Long Title Name Here");
    expect(fuzzyScore("slack", short)).toBeGreaterThan(
      fuzzyScore("slack", long),
    );
    expect(ids(prefilter("slack", [long, short]).all)).toEqual([
      short.id,
      long.id,
    ]);
  });
});

describe("prefilter", () => {
  it("exposes the default threshold", () => {
    expect(MIN_FUZZY).toBe(0.15);
  });

  it("keeps every matching candidate in fuzzy order", () => {
    const server = candidate("Slack MCP", { kind: "mcp_server" });
    const person = candidate("Alice Slack", { kind: "person" });
    const unrelated = candidate("Jira");
    expect(ids(prefilter("slack", [person, server, unrelated]).all)).toEqual([
      server.id,
      person.id,
    ]);
  });

  it("honours a custom minimum fuzzy score", () => {
    const candidates = [
      candidate("Slack"),
      candidate("Slackbot"),
      candidate("Sales Lookup Access Key"),
    ];
    expect(prefilter("slack", candidates, { minFuzzy: 0.5 }).all).toHaveLength(
      2,
    );
  });

  it("returns nothing for an empty query", () => {
    expect(prefilter("", [candidate("Slack")]).all).toEqual([]);
  });
});

describe("rank", () => {
  it("keeps fuzzy order and opens every result", () => {
    const rows = rank(
      prefilter("slack", [candidate("Alice Slack"), candidate("Slack")]),
    );
    expect(ids(rows)).toEqual(["id:Slack", "id:Alice Slack"]);
    expect(rows.every((row) => row.verb === "open")).toBe(true);
  });
});

describe("raw detected AI matches", () => {
  it.each([".", ".."])(
    "keeps the exact raw ID %s without matching punctuation substrings",
    (query) => {
      const exact = candidate("Custom tool", {
        kind: "ai_detection",
        id: `ai_detection:assistant:${query}`,
      });
      const other = candidate("Other tool", {
        kind: "ai_detection",
        id: `ai_detection:assistant:${query}x`,
      });
      const page = candidate(query);
      expect(ids(rank(prefilter(` ${query} `, [page, other, exact])))).toEqual([
        exact.id,
      ]);
    },
  );

  it("matches exact display names case-insensitively, not arbitrary keyword punctuation", () => {
    const named = candidate("..", {
      kind: "ai_detection",
      id: "ai_detection:assistant:custom-id",
    });
    const alias = candidate("Other tool", {
      kind: "ai_detection",
      id: "ai_detection:assistant:other",
      keywords: [".."],
    });
    expect(ids(rank(prefilter("..", [alias, named])))).toEqual([named.id]);
    const regular = candidate("Custom tool", {
      kind: "ai_detection",
      id: "ai_detection:assistant:custom-id",
    });
    expect(ids(rank(prefilter(" CUSTOM-ID ", [regular])))).toEqual([
      regular.id,
    ]);
  });

  it.each([
    { title: "Cursor", id: "cursor" },
    { title: "Cursor", id: "custom-editor" },
    { title: "Long custom editor name", id: "cursor" },
  ])(
    "ranks raw exact detection $id / $title before a higher fuzzy score",
    ({ title, id }) => {
      const exact = candidate(title, {
        kind: "ai_detection",
        id: `ai_detection:assistant:${id}`,
        keywords: [id],
      });
      const substring = candidate("Bot", {
        kind: "ai_detection",
        id: "ai_detection:assistant:cursor-helper",
        keywords: ["cursor-helper"],
      });
      expect(fuzzyScore("cursor", substring)).toBeGreaterThan(
        fuzzyScore("cursor", exact),
      );
      expect(ids(rank(prefilter(" CuRsOr ", [substring, exact])))).toEqual([
        exact.id,
        substring.id,
      ]);
    },
  );

  it("prioritizes exact raw IDs over display names and preserves fuzzy ordering below them", () => {
    const exactLow = candidate("Long custom editor name", {
      kind: "ai_detection",
      id: "ai_detection:assistant:cursor",
      keywords: ["cursor"],
    });
    const exactHigh = candidate("Cursor", {
      kind: "ai_detection",
      id: "ai_detection:assistant:custom-editor",
    });
    const fuzzyHigh = candidate("Bot", {
      kind: "ai_detection",
      id: "ai_detection:assistant:cursor-helper",
      keywords: ["cursor-helper"],
    });
    const fuzzyLow = candidate("A longer helper", {
      kind: "ai_detection",
      id: "ai_detection:assistant:another-helper",
      keywords: ["cursor-helper"],
    });
    const rows = rank(
      prefilter("cursor", [fuzzyLow, exactLow, fuzzyHigh, exactHigh]),
    );
    expect(ids(rows)).toEqual([
      exactLow.id,
      exactHigh.id,
      fuzzyHigh.id,
      fuzzyLow.id,
    ]);
    expect(rows[1]!.fuzzy).toBeGreaterThan(rows[0]!.fuzzy);
    expect(rows[2]!.fuzzy).toBeGreaterThan(rows[3]!.fuzzy);
    expect(rows[2]!.fuzzy).toBeGreaterThan(rows[0]!.fuzzy);
  });

  it("leaves ordinary fuzzy scores and ranking unchanged", () => {
    const candidates = [
      candidate("Slack"),
      candidate("Slack Connect"),
      candidate("My Slack", {
        kind: "ai_detection",
        id: "ai_detection:assistant:custom",
      }),
    ];
    const rows = rank(prefilter("slack", candidates));
    expect(rows.map((row) => row.candidate.title)).toEqual([
      "Slack",
      "My Slack",
      "Slack Connect",
    ]);
    for (const row of rows)
      expect(row.score).toBe(fuzzyScore("slack", row.candidate));
  });
});

describe("exact detection precedence", () => {
  it("keeps the exact page's ordinary fuzzy prefix above exact detections consistently", () => {
    const page = candidate("Guardrails", { id: "action:nav-page-guardrails" });
    const server = candidate("Bot", {
      kind: "mcp_server",
      keywords: ["guardrails"],
    });
    const detection = candidate("Custom tool", {
      kind: "ai_detection",
      id: "ai_detection:assistant:guardrails",
    });
    expect(fuzzyScore("guardrails", server)).toBeGreaterThan(
      fuzzyScore("guardrails", page),
    );
    for (const candidates of [
      [page, detection, server],
      [page, server, detection],
      [server, page, detection],
      [server, detection, page],
      [detection, page, server],
      [detection, server, page],
    ]) {
      expect(ids(rank(prefilter("guardrails", candidates)))).toEqual([
        server.id,
        page.id,
        detection.id,
      ]);
    }
  });

  it("retains only current-query API-confirmed punctuation detections below exact identities", () => {
    const confirmed = candidate("C++ Assistant", {
      kind: "ai_detection",
      id: "ai_detection:assistant:cpp-assistant",
      aiDetectionSearchQuery: "++",
    });
    const exact = candidate("Custom tool", {
      kind: "ai_detection",
      id: "ai_detection:assistant:++",
    });
    const unconfirmed = candidate("Other C++", { kind: "ai_detection" });
    const server = candidate("C++ Server", {
      kind: "mcp_server",
      aiDetectionSearchQuery: "++",
    });
    expect(
      ids(rank(prefilter(" ++ ", [confirmed, unconfirmed, server, exact]))),
    ).toEqual([exact.id, confirmed.id]);
    expect(prefilter("--", [confirmed]).all).toEqual([]);
    expect(prefilter("", [confirmed]).all).toEqual([]);
  });

  it("retains current-query API-confirmed Unicode substring matches", () => {
    const confirmed = candidate("ΟΣ Agent", {
      kind: "ai_detection",
      id: "ai_detection:assistant:my-tool",
      aiDetectionSearchQuery: "οσ",
    });
    const unconfirmed = candidate("ΟΣ Agent", {
      kind: "ai_detection",
      id: "ai_detection:assistant:unconfirmed",
    });
    const server = candidate("ΟΣ Agent", {
      kind: "mcp_server",
      aiDetectionSearchQuery: "οσ",
    });
    expect(fuzzyScore("οσ", confirmed)).toBe(0);
    expect(
      ids(rank(prefilter("οσ", [unconfirmed, server, confirmed]))),
    ).toEqual([confirmed.id]);
    expect(
      prefilter("ος", [{ ...confirmed, title: "Other tool" }]).all,
    ).toEqual([]);
  });

  it.each([
    {
      pageTitle: "MCP Sign-in",
      keywords: ["sessions"],
      resourceTitle: "Sessions",
    },
    { pageTitle: "Sessions", keywords: [], resourceTitle: "Bot" },
  ])(
    "preserves fuzzy ranking for unrelated page $pageTitle",
    ({ pageTitle, keywords, resourceTitle }) => {
      const page = candidate(pageTitle, {
        id: "action:nav-page-mcp-sessions",
        keywords,
      });
      const server = candidate(resourceTitle, {
        id: "mcp:sessions",
        kind: "mcp_server",
        keywords: ["sessions"],
      });
      expect(fuzzyScore("sessions", server)).toBeGreaterThan(
        fuzzyScore("sessions", page),
      );
      const rows = rank(prefilter("sessions", [page, server]));
      expect(ids(rows)).toEqual([server.id, page.id]);
      for (const row of rows)
        expect(row.score).toBe(fuzzyScore("sessions", row.candidate));
    },
  );

  it("keeps the Shadow AI overview title ahead of tab aliases", () => {
    const overview = candidate("Shadow AI", {
      id: "action:nav-page-shadow-mcp",
    });
    const detections = candidate("AI Detections", {
      id: "action:nav-page-shadow-mcp?tab=ai",
      keywords: ["shadow ai", "scan results"],
    });
    const targets = candidate("Scan Targets", {
      id: "action:nav-page-shadow-mcp?tab=targets",
      keywords: ["shadow ai"],
    });
    const pages = [targets, detections, overview];
    expect(rank(prefilter("Shadow AI", pages))[0]?.candidate).toBe(overview);
    expect(rank(prefilter("scan results", pages))[0]?.candidate).toBe(
      detections,
    );
  });

  it.each(["scan results", "AI Detections"])(
    "keeps the whole-query page title or shortcut %s ahead of detection names",
    (query) => {
      const page = candidate("AI Detections", {
        id: "action:nav-page-shadow-mcp?tab=ai",
        keywords: ["scan results"],
      });
      const detection = candidate(query, {
        kind: "ai_detection",
        id: "ai_detection:assistant:custom-tool",
      });
      expect(ids(rank(prefilter(query, [detection, page])))).toEqual([
        page.id,
        detection.id,
      ]);
    },
  );

  it("preserves fuzzy score and title ordering within the raw-ID tier", () => {
    const detections = ["Zeta", "Beta", "Long custom editor name"].map(
      (title, index) =>
        candidate(title, {
          kind: "ai_detection",
          id: `ai_detection:category${index}:cursor`,
          keywords: ["cursor"],
        }),
    );
    expect(
      rank(prefilter("cursor", detections)).map((row) => row.candidate.title),
    ).toEqual(["Beta", "Zeta", "Long custom editor name"]);
  });

  it.each([
    ["ΟΣ", "οσ"],
    ["οσ", "ΟΣ"],
    ["İ", "i"],
    ["i", "İ"],
  ])(
    "matches backend simple lowercase for query %s and name/ID %s",
    (query, value) => {
      for (const detection of [
        candidate(value, {
          kind: "ai_detection",
          id: "ai_detection:assistant:other",
        }),
        candidate("Unrelated name", {
          kind: "ai_detection",
          id: `ai_detection:assistant:${value}`,
        }),
      ]) {
        expect(ids(rank(prefilter(query, [detection])))).toEqual([
          detection.id,
        ]);
      }
    },
  );

  it("does not treat Greek final sigma as a simple lowercase equivalent", () => {
    const detection = candidate("ς", {
      kind: "ai_detection",
      id: "ai_detection:assistant:other",
    });
    expect(prefilter("Σ", [detection]).all).toEqual([]);
  });
});

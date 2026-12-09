import { expect, it } from "vitest";
import { matchesAllGitHubRepositories } from "./githubRepositoryScope";

const issuer = "https://token.actions.githubusercontent.com";

it.each([
  ["r*", "wildcard", true],
  ["repo*", "wildcard", true],
  ["repo:*", "wildcard", true],
  ["repo", "exact", false],
  ["repo:my-org/*", "wildcard", false],
  ["repo:my-org/my-repo:*", "wildcard", false],
])("detects all-repository coverage for %s (%s)", (subject, kind, expected) => {
  expect(matchesAllGitHubRepositories(issuer, subject, kind)).toBe(expected);
});

it.each([
  `${issuer}/enterprise`,
  "https://issuer.example",
  `${issuer}:443`,
  `${issuer}:0443`,
  `${issuer}/`,
  `${issuer}/other/..`,
  issuer.replace("token", "TOKEN"),
])(
  "does not warn for a spelling that standard tokens cannot verify against: %s",
  (spelling) => {
    expect(matchesAllGitHubRepositories(spelling, "repo*", "wildcard")).toBe(
      false,
    );
  },
);

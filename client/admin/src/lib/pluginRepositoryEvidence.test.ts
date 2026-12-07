import { describe, expect, it } from "vitest";
import {
  parseRepositoryEvidence,
  verifiedRepositoryEvidence,
} from "./pluginRepositoryEvidence";

const record = {
  project_id: "00000000-0000-4000-8000-000000000001",
  repository_id: "9223372036854775807",
  evidence: "Historical provision record",
};

describe("parseRepositoryEvidence", () => {
  it("preserves the maximum signed 64-bit repository ID as a string", () => {
    expect(parseRepositoryEvidence(JSON.stringify([record]))).toEqual([
      {
        projectId: record.project_id,
        repositoryId: record.repository_id,
        evidence: record.evidence,
      },
    ]);
  });

  it.each([
    [
      "a nil project UUID",
      { project_id: "00000000-0000-0000-0000-000000000000" },
      "Enter the exact project UUID.",
    ],
    [
      "an out-of-range repository ID",
      { repository_id: "9223372036854775808" },
      "Enter the GitHub repository ID as a positive decimal string.",
    ],
    [
      "an unknown field",
      { repo_name: "not evidence" },
      "Unexpected field: repo_name.",
    ],
  ])("rejects %s", (_case, fields, error) => {
    expect(() =>
      parseRepositoryEvidence(JSON.stringify([{ ...record, ...fields }])),
    ).toThrow(`Record 1: ${error}`);
  });
});

describe("verifiedRepositoryEvidence", () => {
  it.each([
    ["repeated verified results", ["verified", "verified"]],
    ["a missing result", []],
    ["a non-verified result", ["conflict"]],
  ])("excludes entries with %s", (_case, statuses) => {
    const [excluded, verified] = parseRepositoryEvidence(
      JSON.stringify([
        record,
        {
          ...record,
          project_id: "00000000-0000-4000-8000-000000000002",
          repository_id: "123",
        },
      ]),
    );
    if (!excluded || !verified)
      throw new Error("Expected two evidence entries");
    expect(
      verifiedRepositoryEvidence(
        [excluded, verified],
        [
          ...statuses.map((status) => ({
            projectId: excluded.projectId,
            status,
          })),
          { projectId: verified.projectId, status: "verified" },
        ],
      ),
    ).toEqual([verified]);
  });
});

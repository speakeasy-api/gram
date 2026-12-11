// @vitest-environment node
import { encodeJSON } from "@gram/client/lib/encodings.js";
import { AddSkillVersionRequestBody$outboundSchema } from "@gram/client/models/components/addskillversionrequestbody.js";
import { CreateSkillRequestBody$outboundSchema } from "@gram/client/models/components/createskillrequestbody.js";
import { describe, expect, it } from "vitest";
import * as z from "zod/v4-mini";

// Supporting files go through the SDK's JSON encoder as base64. A file well
// under the 5 MB limit must serialize without hitting engine argument limits.
describe("supporting file serialization", () => {
  const bytes = new Uint8Array(1024 * 1024).map((_, i) => (i * 31) % 256);
  const files = [{ path: "assets/asset.bin", content: bytes }];

  it.each([
    [
      "create",
      () =>
        z.parse(CreateSkillRequestBody$outboundSchema, {
          content: "---\nname: x\n---\n",
          files,
        }),
    ],
    [
      "addVersion",
      () =>
        z.parse(AddSkillVersionRequestBody$outboundSchema, {
          id: "skill_a",
          content: "---\nname: x\n---\n",
          files,
        }),
    ],
  ])("encodes a 1 MB file for %s", (_operation, payload) => {
    const body = encodeJSON("body", payload(), { explode: true });
    const sent = JSON.parse(body ?? "{}") as { files: { content: string }[] };
    // Compare as base64 strings: deep equality over a million bytes is slow.
    expect(sent.files[0]?.content).toBe(Buffer.from(bytes).toString("base64"));
  });
});

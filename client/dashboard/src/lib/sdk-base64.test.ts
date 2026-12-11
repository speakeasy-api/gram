// @vitest-environment node
import { describe, expect, it } from "vitest";
import { bytesFromBase64, bytesToBase64 } from "@gram/client/lib/base64.js";

describe("SDK base64 encoding", () => {
  // Skill supporting files are sent as bytes of up to 5 MiB. Spreading every
  // byte as a function argument overflows the engine's argument limit long
  // before that, so the encoder has to work in chunks.
  it("encodes a 5 MiB file without overflowing the argument limit", () => {
    const bytes = new Uint8Array(5 * 1024 * 1024);
    for (let i = 0; i < bytes.length; i++) {
      bytes[i] = i % 251;
    }

    const encoded = bytesToBase64(bytes);

    expect(encoded).toBe(Buffer.from(bytes).toString("base64"));
    expect(bytesFromBase64(encoded)).toEqual(bytes);
  });

  it("encodes small and empty inputs", () => {
    expect(bytesToBase64(new Uint8Array([97]))).toBe("YQ==");
    expect(bytesToBase64(new Uint8Array())).toBe("");
  });
});

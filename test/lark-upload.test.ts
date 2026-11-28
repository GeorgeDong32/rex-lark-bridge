import { describe, expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { classifyUpload, MAX_FILE_BYTES, MAX_IMAGE_BYTES } from "../src/bridge/lark-upload.ts";

describe("classifyUpload", () => {
  const dir = mkdtempSync(join(tmpdir(), "rlb-upload-"));
  const mk = (name: string) => {
    const p = join(dir, name);
    writeFileSync(p, "x");
    return p;
  };

  test("images by extension, everything else as a typed file", () => {
    expect(classifyUpload(mk("a.png"))).toEqual({ kind: "image", name: "a.png" });
    expect(classifyUpload(mk("b.JPG"))).toEqual({ kind: "image", name: "b.JPG" });
    expect(classifyUpload(mk("c.pdf"))).toEqual({ kind: "file", fileType: "pdf", name: "c.pdf" });
    expect(classifyUpload(mk("d.docx"))).toEqual({ kind: "file", fileType: "doc", name: "d.docx" });
    expect(classifyUpload(mk("e.bin"))).toEqual({ kind: "file", fileType: "stream", name: "e.bin" });
  });

  test("size limits and bad paths give a readable reason", () => {
    expect(() => classifyUpload(mk("big.png"), MAX_IMAGE_BYTES + 1)).toThrow("超过 10 MiB");
    expect(() => classifyUpload(mk("big.zip"), MAX_FILE_BYTES + 1)).toThrow("超过 30 MiB");
    expect(() => classifyUpload("relative.png")).toThrow("绝对路径");
    expect(() => classifyUpload(join(dir, "missing.png"))).toThrow("文件不存在");
    expect(() => classifyUpload(dir)).toThrow("文件不存在");
  });
});

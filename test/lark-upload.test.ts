import { describe, expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { classifyUpload, createUploader, MAX_FILE_BYTES, MAX_IMAGE_BYTES } from "../src/bridge/lark-upload.ts";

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

describe("createUploader", () => {
  test("the upload carries the file itself under its name: what Feishu receives is the bytes on disk, sent as one stream", async () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-upload-send-"));
    const path = join(dir, "note.txt");
    writeFileSync(path, "hello from disk");
    let received: { name: string; type: string; fileName: string; text: string } | null = null;
    const server = Bun.serve({
      port: 0,
      async fetch(req) {
        const form = await req.formData();
        const file = form.get("file") as File;
        received = { name: form.get("file_name") as string, type: req.headers.get("content-type") ?? "", fileName: file.name, text: await file.text() };
        return Response.json({ code: 0, data: { file_key: "file_k" } });
      },
    });
    const rest = {
      postForm: (p: string, form: FormData) => fetch(`http://127.0.0.1:${server.port}${p}`, { method: "POST", body: form }),
      postJson: async () => Response.json({ code: 0 }),
      get: async () => {
        throw new Error("unused");
      },
      delete: async () => {
        throw new Error("unused");
      },
      botName: async () => undefined,
    };
    try {
      const meta = await createUploader({ rest }).send("oc_x", path);
      expect(meta).toEqual({ kind: "file", fileType: "stream", name: "note.txt" });
      expect(received).toMatchObject({ name: "note.txt", fileName: "note.txt", text: "hello from disk" });
      expect(received!.type).toMatch(/^multipart\/form-data; boundary=/);
    } finally {
      await server.stop(true);
    }
  });

  test("a caller that has already classified the file hands its answer over, and the file is not looked at again", async () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-upload-send-"));
    const path = join(dir, "report.pdf");
    writeFileSync(path, "%PDF-1.4");
    let received: { fileType: string; name: string; text: string } | null = null;
    const server = Bun.serve({
      port: 0,
      async fetch(req) {
        const form = await req.formData();
        received = { fileType: form.get("file_type") as string, name: form.get("file_name") as string, text: await (form.get("file") as File).text() };
        return Response.json({ code: 0, data: { file_key: "file_k" } });
      },
    });
    const rest = {
      postForm: (p: string, form: FormData) => fetch(`http://127.0.0.1:${server.port}${p}`, { method: "POST", body: form }),
      postJson: async () => Response.json({ code: 0 }),
      get: async () => {
        throw new Error("unused");
      },
      delete: async () => {
        throw new Error("unused");
      },
      botName: async () => undefined,
    };
    try {
      const meta = await createUploader({ rest }).send("oc_x", path, { kind: "file", fileType: "pdf", name: "renamed.pdf" });
      expect(meta).toEqual({ kind: "file", fileType: "pdf", name: "renamed.pdf" });
      expect(received!).toEqual({ fileType: "pdf", name: "renamed.pdf", text: "%PDF-1.4" });
    } finally {
      await server.stop(true);
    }
  });
});

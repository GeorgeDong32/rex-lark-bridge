import { existsSync, statSync } from "node:fs";
import { basename, extname, isAbsolute } from "node:path";
import { createTenantTokenProvider, larkBase, type LarkDomain } from "./lark-resources.ts";

/**
 * The second (and last) place that talks to Feishu's REST API directly: `rex-lark reply --file`.
 * The Chat SDK adapter can neither upload nor send binary messages, so this mirrors the download
 * side — one module, nothing else calls the REST API.
 */

export type UploadKind = "image" | "file";
export interface UploadMeta {
  kind: UploadKind;
  /** Feishu's `file_type` for the file endpoint. */
  fileType?: string;
  name: string;
}

const IMAGE_EXTS = new Set(["png", "jpg", "jpeg", "gif", "webp", "bmp"]);
const FILE_TYPES: Record<string, string> = { opus: "opus", mp4: "mp4", pdf: "pdf", doc: "doc", docx: "doc", xls: "xls", xlsx: "xls", ppt: "ppt", pptx: "ppt" };
/** Feishu's hard limits. */
export const MAX_IMAGE_BYTES = 10 * 1024 * 1024;
export const MAX_FILE_BYTES = 30 * 1024 * 1024;

/** What a path will be sent as; throws a user-readable reason when it cannot be sent. */
export function classifyUpload(path: string, size: number | null = null): UploadMeta {
  if (!isAbsolute(path)) throw new Error("路径必须是绝对路径");
  if (!existsSync(path) || !statSync(path).isFile()) throw new Error("文件不存在");
  const bytes = size ?? statSync(path).size;
  const ext = extname(path).slice(1).toLowerCase();
  const name = basename(path);
  if (IMAGE_EXTS.has(ext)) {
    if (bytes > MAX_IMAGE_BYTES) throw new Error(`${name} 超过 10 MiB（图片上限）`);
    return { kind: "image", name };
  }
  if (bytes > MAX_FILE_BYTES) throw new Error(`${name} 超过 30 MiB（文件上限）`);
  return { kind: "file", fileType: FILE_TYPES[ext] ?? "stream", name };
}

export interface Uploader {
  /** Upload `path` and post it to the chat as an image / file message. */
  send(chatId: string, path: string): Promise<UploadMeta>;
}

export function createUploader(opts: { appId: string; appSecret: string; domain: LarkDomain }): Uploader {
  const base = larkBase(opts.domain);
  const tenantToken = createTenantTokenProvider(opts);

  async function upload(path: string, meta: UploadMeta): Promise<string> {
    const form = new FormData();
    const blob = new Blob([await Bun.file(path).bytes()]);
    if (meta.kind === "image") {
      form.set("image_type", "message");
      form.set("image", blob, meta.name);
    } else {
      form.set("file_type", meta.fileType!);
      form.set("file_name", meta.name);
      form.set("file", blob, meta.name);
    }
    const res = await fetch(`${base}/open-apis/im/v1/${meta.kind}s`, {
      method: "POST",
      headers: { Authorization: `Bearer ${await tenantToken()}` },
      body: form,
    });
    const body = (await res.json()) as { code?: number; msg?: string; data?: Record<string, string> };
    const key = meta.kind === "image" ? body.data?.image_key : body.data?.file_key;
    if (!key) throw new Error(`上传 ${meta.name} 失败：${body.code ?? res.status} ${body.msg ?? ""}`.trim());
    return key;
  }

  return {
    async send(chatId, path) {
      const meta = classifyUpload(path);
      const key = await upload(path, meta);
      const content = meta.kind === "image" ? { image_key: key } : { file_key: key };
      const res = await fetch(`${base}/open-apis/im/v1/messages?receive_id_type=chat_id`, {
        method: "POST",
        headers: { "content-type": "application/json", Authorization: `Bearer ${await tenantToken()}` },
        body: JSON.stringify({ receive_id: chatId, msg_type: meta.kind, content: JSON.stringify(content) }),
      });
      const body = (await res.json()) as { code?: number; msg?: string };
      if (body.code !== 0) throw new Error(`发送 ${meta.name} 失败：${body.code ?? res.status} ${body.msg ?? ""}`.trim());
      return meta;
    },
  };
}

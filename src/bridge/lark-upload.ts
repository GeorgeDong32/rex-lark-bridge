import { statSync } from "node:fs";
import { basename, extname, isAbsolute } from "node:path";
import type { LarkRest } from "./lark-rest.ts";

/**
 * `rex-lark reply --file`: upload a local file through the REST adapter and post it as an image / file message.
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
  const st = statSync(path, { throwIfNoEntry: false });
  if (!st?.isFile()) throw new Error("文件不存在");
  const bytes = size ?? st.size;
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
  /** Upload `path` and post it to the chat as an image / file message; `meta` is the caller's classification when it has one. */
  send(chatId: string, path: string, meta?: UploadMeta): Promise<UploadMeta>;
}

export function createUploader(opts: { rest: LarkRest }): Uploader {
  async function upload(path: string, meta: UploadMeta): Promise<string> {
    const form = new FormData();
    const blob = Bun.file(path); // read from disk as the request goes out, not into memory first
    if (meta.kind === "image") {
      form.set("image_type", "message");
      form.set("image", blob, meta.name);
    } else {
      form.set("file_type", meta.fileType!);
      form.set("file_name", meta.name);
      form.set("file", blob, meta.name);
    }
    const body = (await (await opts.rest.postForm(`/open-apis/im/v1/${meta.kind}s`, form)).json()) as {
      code?: number;
      msg?: string;
      data?: Record<string, string>;
    };
    const key = meta.kind === "image" ? body.data?.image_key : body.data?.file_key;
    if (!key) throw new Error(`上传 ${meta.name} 失败：${body.code ?? ""} ${body.msg ?? ""}`.trim());
    return key;
  }

  return {
    async send(chatId, path, meta = classifyUpload(path)) {
      const key = await upload(path, meta);
      const content = meta.kind === "image" ? { image_key: key } : { file_key: key };
      const body = (await (
        await opts.rest.postJson("/open-apis/im/v1/messages?receive_id_type=chat_id", {
          receive_id: chatId,
          msg_type: meta.kind,
          content: JSON.stringify(content),
        })
      ).json()) as {
        code?: number;
        msg?: string;
      };
      if (body.code !== 0) throw new Error(`发送 ${meta.name} 失败：${body.code ?? ""} ${body.msg ?? ""}`.trim());
      return meta;
    },
  };
}

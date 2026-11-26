import { mkdirSync, readdirSync, statSync, unlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export interface ResourceRef {
  type: "image" | "file";
  fileKey: string;
  fileName?: string;
}

export interface FetchedResource {
  path: string;
  kind: "image" | "file";
}

export interface ResourceFetcher {
  fetch(messageId: string, resources: ResourceRef[]): Promise<FetchedResource[]>;
  /** The bot as Feishu shows it (app name), so `rex-lark bind` can name it. */
  botName(): Promise<string | undefined>;
}

export interface ResourceFetcherOptions {
  appId: string;
  appSecret: string;
  domain: "feishu" | "lark";
  dir: string;
  onError?: (message: string) => void;
}

const MAX_RESOURCES_PER_MESSAGE = 10;
const INBOX_RETENTION_MS = 7 * 24 * 3600 * 1000;

/** Read a body up to `max` bytes; null when it would exceed it. */
async function readCapped(res: Response, max: number): Promise<Buffer | null> {
  if (!res.body) return Buffer.alloc(0);
  const reader = res.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    total += value.byteLength;
    if (total > max) {
      await reader.cancel();
      return null;
    }
    chunks.push(value);
  }
  return Buffer.concat(chunks);
}

function pruneInbox(dir: string): void {
  const cutoff = Date.now() - INBOX_RETENTION_MS;
  try {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name);
      try {
        if (statSync(p).isFile() && statSync(p).mtimeMs < cutoff) unlinkSync(p);
      } catch {
        // raced with another prune; fine
      }
    }
  } catch {
    // no inbox yet
  }
}
const MAX_RESOURCE_BYTES = 20 * 1024 * 1024;

const EXT_BY_TYPE: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/gif": "gif",
  "image/webp": "webp",
  "application/pdf": "pdf",
  "text/plain": "txt",
};

/**
 * The one place that talks to Feishu's REST API directly: the Chat SDK adapter exposes which
 * resources a message carries but offers no way to download them. Everything else stays on the adapter.
 */
export function createResourceFetcher(opts: ResourceFetcherOptions): ResourceFetcher {
  const base = opts.domain === "lark" ? "https://open.larksuite.com" : "https://open.feishu.cn";
  let token: { value: string; expiresAt: number } | null = null;

  async function tenantToken(): Promise<string> {
    if (token && token.expiresAt > Date.now() + 60_000) return token.value;
    const res = await fetch(`${base}/open-apis/auth/v3/tenant_access_token/internal`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ app_id: opts.appId, app_secret: opts.appSecret }),
    });
    const body = (await res.json()) as { code?: number; tenant_access_token?: string; expire?: number };
    if (!body.tenant_access_token) throw new Error(`取 tenant_access_token 失败：${body.code ?? res.status}`);
    token = { value: body.tenant_access_token, expiresAt: Date.now() + (body.expire ?? 3600) * 1000 };
    return token.value;
  }

  async function download(messageId: string, ref: ResourceRef, index: number): Promise<FetchedResource> {
    const bearer = await tenantToken();
    const res = await fetch(`${base}/open-apis/im/v1/messages/${encodeURIComponent(messageId)}/resources/${encodeURIComponent(ref.fileKey)}?type=${ref.type}`, {
      headers: { Authorization: `Bearer ${bearer}` },
    });
    const contentType = res.headers.get("content-type") ?? "";
    if (!res.ok || contentType.startsWith("application/json")) {
      const text = await res.text();
      throw new Error(`下载 ${ref.type} ${ref.fileKey} 失败：${res.status} ${text.slice(0, 200)}`);
    }
    const declared = Number(res.headers.get("content-length") ?? Number.NaN);
    if (declared > MAX_RESOURCE_BYTES) {
      await res.body?.cancel();
      throw new Error(`${ref.fileKey} 太大（${declared} 字节），跳过`);
    }
    // Stream: stop reading at the cap instead of materialising a huge body first.
    const bytes = await readCapped(res, MAX_RESOURCE_BYTES);
    if (bytes === null) throw new Error(`${ref.fileKey} 超过 ${MAX_RESOURCE_BYTES} 字节，跳过`);
    mkdirSync(opts.dir, { recursive: true });
    // The extension ends up in a path that is typed into a terminal: letters and digits only.
    const ext = (EXT_BY_TYPE[contentType.split(";")[0]!.trim().toLowerCase()] ?? (ref.fileName?.split(".").at(-1) || "bin")).replace(/[^A-Za-z0-9]/g, "").slice(0, 10) || "bin";
    const stem = (ref.fileName?.replace(/\.[^.]*$/, "") || ref.fileKey).replace(/[^A-Za-z0-9._-]+/g, "_").slice(0, 60);
    const path = join(opts.dir, `${messageId}-${index}-${stem}.${ext}`);
    writeFileSync(path, bytes, { mode: 0o600 });
    return { path, kind: ref.type };
  }

  return {
    async botName() {
      const bearer = await tenantToken();
      const res = await fetch(`${base}/open-apis/bot/v3/info`, { headers: { Authorization: `Bearer ${bearer}` } });
      const body = (await res.json()) as { bot?: { app_name?: string } };
      return body.bot?.app_name || undefined;
    },
    async fetch(messageId, resources) {
      pruneInbox(opts.dir);
      const out: FetchedResource[] = [];
      if (resources.length > MAX_RESOURCES_PER_MESSAGE) opts.onError?.(`一条消息带了 ${resources.length} 个附件，只取前 ${MAX_RESOURCES_PER_MESSAGE} 个`);
      for (const [i, ref] of resources.slice(0, MAX_RESOURCES_PER_MESSAGE).entries()) {
        try {
          out.push(await download(messageId, ref, i + 1));
        } catch (err) {
          opts.onError?.(err instanceof Error ? err.message : String(err));
        }
      }
      return out;
    },
  };
}

/** Strip the channel's placeholders for resources (`![image](key)`, `<file key=… name=…/>`) from the text. */
export function stripResourcePlaceholders(text: string): string {
  return text
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/<(?:file|audio|video|img|media)[^>]*\/>/g, "")
    .replace(/\s{2,}/g, " ")
    .trim();
}

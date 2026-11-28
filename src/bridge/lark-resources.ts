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
  /** Stop the daily retention sweep (on shutdown). */
  stop(): void;
  fetch(messageId: string, resources: ResourceRef[]): Promise<FetchedResource[]>;
  /** The bot as Feishu shows it (app name), so `rex-lark bind` can name it. */
  botName(): Promise<string | undefined>;
}

export interface ResourceFetcherOptions {
  appId: string;
  appSecret: string;
  domain: LarkDomain;
  dir: string;
  /** Total inbox budget; the oldest files go first once it is exceeded. */
  maxBytes?: number;
  onError?: (message: string) => void;
  onLog?: (message: string) => void;
}

/** Milliseconds until the next local HH:00 (tomorrow if today's has passed). */
export function msUntilNextLocalHour(hour: number, now: Date = new Date()): number {
  const next = new Date(now);
  next.setHours(hour, 0, 0, 0);
  if (next.getTime() <= now.getTime()) next.setDate(next.getDate() + 1);
  return next.getTime() - now.getTime();
}

/** Run `task` every day at local HH:00. Returns a stop handle. */
export function scheduleDaily(hour: number, task: () => void): { stop(): void } {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const run = () => {
    try {
      task();
    } finally {
      timer = setTimeout(run, msUntilNextLocalHour(hour));
    }
  };
  timer = setTimeout(run, msUntilNextLocalHour(hour));
  return {
    stop() {
      if (timer) clearTimeout(timer);
      timer = undefined;
    },
  };
}

const MAX_RESOURCES_PER_MESSAGE = 10;
const INBOX_RETENTION_MS = 7 * 24 * 3600 * 1000;
/** Local hour at which the inbox is swept even when nothing new arrived. */
export const INBOX_SWEEP_HOUR = 3;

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

/**
 * Enforce the inbox retention and, when given, the total size budget (oldest files first).
 * Returns how many files each rule removed.
 */
export function pruneInbox(dir: string, now: number = Date.now(), maxBytes?: number): { expired: number; evicted: number } {
  const out = { expired: 0, evicted: 0 };
  const cutoff = now - INBOX_RETENTION_MS;
  const kept: { path: string; mtimeMs: number; size: number }[] = [];
  try {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name);
      try {
        const st = statSync(p);
        if (!st.isFile()) continue;
        if (st.mtimeMs < cutoff) {
          unlinkSync(p);
          out.expired++;
        } else {
          kept.push({ path: p, mtimeMs: st.mtimeMs, size: st.size });
        }
      } catch {
        // raced with another prune; fine
      }
    }
  } catch {
    // no inbox yet
  }
  if (maxBytes !== undefined) {
    let total = kept.reduce((n, f) => n + f.size, 0);
    for (const f of kept.sort((a, b) => a.mtimeMs - b.mtimeMs)) {
      if (total <= maxBytes) break;
      try {
        unlinkSync(f.path);
        total -= f.size;
        out.evicted++;
      } catch {
        // already gone
      }
    }
  }
  return out;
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
export type LarkDomain = "feishu" | "lark";

export function larkBase(domain: LarkDomain): string {
  return domain === "lark" ? "https://open.larksuite.com" : "https://open.feishu.cn";
}

/** Tenant token with a one-minute safety margin; shared by the download and upload modules. */
export function createTenantTokenProvider(opts: { appId: string; appSecret: string; domain: LarkDomain }): () => Promise<string> {
  const base = larkBase(opts.domain);
  let token: { value: string; expiresAt: number } | null = null;
  return async function tenantToken(): Promise<string> {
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
  };
}

export function createResourceFetcher(opts: ResourceFetcherOptions): ResourceFetcher {
  const base = larkBase(opts.domain);
  const tenantToken = createTenantTokenProvider(opts);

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

  const sweep = (): void => {
    const { expired, evicted } = pruneInbox(opts.dir, Date.now(), opts.maxBytes);
    if (expired > 0) opts.onLog?.(`inbox 清理：删除 ${expired} 个超过 7 天的附件`);
    if (evicted > 0) opts.onLog?.(`inbox 清理：超出 ${Math.round((opts.maxBytes ?? 0) / 1048576)} MiB 上限，从最旧的删了 ${evicted} 个`);
  };
  // Retention runs on a daily schedule as well as before each download, so a quiet inbox is still cleaned.
  const sweeper = scheduleDaily(INBOX_SWEEP_HOUR, sweep);

  return {
    stop() {
      sweeper.stop();
    },
    async botName() {
      const bearer = await tenantToken();
      const res = await fetch(`${base}/open-apis/bot/v3/info`, { headers: { Authorization: `Bearer ${bearer}` } });
      const body = (await res.json()) as { bot?: { app_name?: string } };
      return body.bot?.app_name || undefined;
    },
    async fetch(messageId, resources) {
      sweep();
      const out: FetchedResource[] = [];
      if (resources.length > MAX_RESOURCES_PER_MESSAGE) opts.onError?.(`一条消息带了 ${resources.length} 个附件，只取前 ${MAX_RESOURCES_PER_MESSAGE} 个`);
      for (const [i, ref] of resources.slice(0, MAX_RESOURCES_PER_MESSAGE).entries()) {
        try {
          out.push(await download(messageId, ref, i + 1));
        } catch (err) {
          opts.onError?.(err instanceof Error ? err.message : String(err));
        }
      }
      sweep(); // keep the budget true after what we just added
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

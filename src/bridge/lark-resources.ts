import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { INBOX_SWEEP_HOUR, inboxFileName, pruneInbox, scheduleDaily } from "./inbox.ts";
import type { LarkRest } from "./lark-rest.ts";

/** An image or file a message carries, as the Chat SDK adapter reports it. */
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
}

export interface ResourceFetcherOptions {
  rest: LarkRest;
  dir: string;
  /** Total inbox budget; the oldest files go first once it is exceeded. */
  maxBytes?: number;
  onError?: (message: string) => void;
  onLog?: (message: string) => void;
}

const MAX_RESOURCES_PER_MESSAGE = 10;
export const MAX_RESOURCE_BYTES = 20 * 1024 * 1024;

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
 * Download a message's resources to local files so the agent can open them with its read tool.
 * Limits: per message and per file, and a stream that stops at the cap instead of materialising it.
 */
export function createResourceFetcher(opts: ResourceFetcherOptions): ResourceFetcher {
  async function download(messageId: string, ref: ResourceRef, index: number): Promise<FetchedResource> {
    const res = await opts.rest.get(
      `/open-apis/im/v1/messages/${encodeURIComponent(messageId)}/resources/${encodeURIComponent(ref.fileKey)}?type=${ref.type}`,
    );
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
    const path = join(opts.dir, inboxFileName(messageId, index, ref, contentType));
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

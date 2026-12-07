import { mkdir, rename, rm, stat, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { inboxFileName } from "./inbox.ts";
import { REST_TIMEOUT_MS, type LarkRest } from "./lark-rest.ts";

/** An image or file a message carries, as Feishu reports it. */
export interface ResourceRef {
  type: "image" | "file";
  fileKey: string;
  fileName?: string;
}

export interface FetchedResource {
  path: string;
  kind: "image" | "file";
  /** The ref this file came from, so the caller can tell which refs did not make it. */
  fileKey: string;
  fileName?: string;
}

export interface ResourceFetcher {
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

/**
 * Download a message's resources to local files so the agent can open them with its read tool.
 * Limits: per message and per file. A body is written to disk as it arrives, under a temporary name it takes
 * for good once it is complete; the file is owner-only from its first byte. A body that turns out too large is
 * thrown away whole rather than counted on its way: counting means handing every chunk to JavaScript, and that
 * costs more memory than the file itself. One that declares no size is only known too large by what has reached
 * the disk, so the temporary file is looked at as it grows and the download is cut off there.
 */
/** How often the temporary file's size is looked at while a body with no declared size is written. */
const SIZE_WATCH_MS = 50;
export function createResourceFetcher(opts: ResourceFetcherOptions): ResourceFetcher {
  async function download(messageId: string, ref: ResourceRef, index: number): Promise<FetchedResource> {
    const cutOff = new AbortController();
    const res = await opts.rest.get(
      `/open-apis/im/v1/messages/${encodeURIComponent(messageId)}/resources/${encodeURIComponent(ref.fileKey)}?type=${ref.type}`,
      REST_TIMEOUT_MS.upload,
      cutOff.signal,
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
    await mkdir(opts.dir, { recursive: true });
    const path = join(opts.dir, inboxFileName(messageId, index, ref, contentType));
    const tmp = `${path}.tmp`;
    const watch = Number.isNaN(declared)
      ? setInterval(
          () =>
            void stat(tmp).then(
              (s) => s.size > MAX_RESOURCE_BYTES && cutOff.abort(),
              () => {},
            ),
          SIZE_WATCH_MS,
        )
      : undefined;
    try {
      await writeFile(tmp, "", { mode: 0o600 });
      await Bun.write(tmp, res.body ?? new Uint8Array());
      const size = (await stat(tmp)).size;
      if (size > MAX_RESOURCE_BYTES) throw new Error(`${ref.fileKey} 超过 ${MAX_RESOURCE_BYTES} 字节，跳过`);
      await rename(tmp, path);
    } catch (err) {
      await rm(tmp, { force: true });
      if (cutOff.signal.aborted) throw new Error(`${ref.fileKey} 超过 ${MAX_RESOURCE_BYTES} 字节，跳过`);
      throw err;
    } finally {
      clearInterval(watch);
    }
    return { path, kind: ref.type, fileKey: ref.fileKey, fileName: ref.fileName };
  }

  return {
    async fetch(messageId, resources) {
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

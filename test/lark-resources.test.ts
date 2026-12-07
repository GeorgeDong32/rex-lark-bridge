import { describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readdirSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createResourceFetcher, MAX_RESOURCE_BYTES, type ResourceRef } from "../src/bridge/lark-resources.ts";
import type { LarkRest } from "../src/bridge/lark-rest.ts";

/** What a fetch's body does when its signal fires: it fails, and nothing more is read from the source. */
function cutBy(source: ReadableStream<Uint8Array>, signal: AbortSignal): ReadableStream<Uint8Array> {
  const reader = source.getReader();
  return new ReadableStream<Uint8Array>({
    async pull(controller) {
      const { value, done } = await reader.read();
      if (signal.aborted) {
        void reader.cancel().catch(() => {});
        controller.error(signal.reason);
      } else if (done) controller.close();
      else controller.enqueue(value!);
    },
    cancel: (reason) => reader.cancel(reason),
  });
}

/** The REST seam's test adapter: answers per resource key, records every call. */
function fakeRest(byKey: Record<string, () => Response>): LarkRest & { calls: string[] } {
  const calls: string[] = [];
  return {
    calls,
    get: async (path, _timeoutMs, signal) => {
      calls.push(path);
      const key = path.match(/resources\/([^?]+)/)?.[1] ?? "";
      const res = byKey[key]?.() ?? new Response("nope", { status: 404 });
      return signal && res.body ? new Response(cutBy(res.body, signal), { status: res.status, headers: res.headers }) : res; // the signal ends the body, as a fetch's does
    },
    postForm: async () => new Response(null, { status: 500 }),
    postJson: async () => new Response(null, { status: 500 }),
    delete: async () => {
      throw new Error("unused");
    },
    botName: async () => "Rex",
  };
}

const ref = (fileKey: string): ResourceRef => ({ type: "image", fileKey, fileName: `${fileKey}.png` });

describe("resource fetcher", () => {
  test("at most 10 resources per message, each written owner-only under a tame name", async () => {
    const rest = fakeRest(
      Object.fromEntries(Array.from({ length: 12 }, (_, i) => [`k${i}`, () => new Response("x".repeat(i + 1), { headers: { "content-type": "image/png" } })])),
    );
    const dir = join(mkdtempSync(join(tmpdir(), "rlb-fetch-")), "inbox");
    const errors: string[] = [];
    const out = await createResourceFetcher({ rest, dir, onError: (m) => void errors.push(m) }).fetch(
      "om_1",
      Array.from({ length: 12 }, (_, i) => ref(`k${i}`)),
    );
    expect(out).toHaveLength(10);
    expect(rest.calls).toHaveLength(10);
    expect(errors).toEqual(["一条消息带了 12 个附件，只取前 10 个"]);
    expect(out[0]!.path).toBe(join(dir, "om_1-1-k0.png"));
    expect(statSync(out[0]!.path).mode & 0o777).toBe(0o600);
  });

  test("a declared or streamed body over the cap is refused and never written", async () => {
    const rest = fakeRest({
      declared: () => new Response("x", { headers: { "content-type": "image/png", "content-length": String(MAX_RESOURCE_BYTES + 1) } }),
      streamed: () => new Response("x".repeat(MAX_RESOURCE_BYTES + 1), { headers: { "content-type": "image/png" } }),
      error: () => new Response('{"code":234006,"msg":"forbidden"}', { status: 403, headers: { "content-type": "application/json" } }),
    });
    const dir = join(mkdtempSync(join(tmpdir(), "rlb-fetch-")), "inbox");
    const errors: string[] = [];
    const fetcher = createResourceFetcher({ rest, dir, onError: (m) => void errors.push(m) });
    const out = await fetcher.fetch("om_1", [ref("declared"), ref("streamed"), ref("error")]);
    expect(out).toEqual([]);
    expect(errors[0]).toContain("太大");
    expect(errors[1]).toContain("超过");
    expect(errors[2]).toContain("403");
    expect(errors[2]).toContain("forbidden");
    expect(readdirSync(dir)).toEqual([]); // nothing half-written is left behind
  });

  test("a body goes to disk as it arrives: while the source stalls, what has arrived is already in the file's temporary name", async () => {
    let release!: () => void;
    const gate = new Promise<void>((resolve) => (release = resolve));
    const mib = new Uint8Array(1024 * 1024).fill(7);
    const rest = fakeRest({
      slow: () =>
        new Response(
          new ReadableStream({
            async start(controller) {
              controller.enqueue(mib);
              controller.enqueue(mib);
              await gate;
              controller.enqueue(mib);
              controller.close();
            },
          }),
          { headers: { "content-type": "image/png" } },
        ),
    });
    const dir = join(mkdtempSync(join(tmpdir(), "rlb-fetch-")), "inbox");
    const fetching = createResourceFetcher({ rest, dir }).fetch("om_1", [ref("slow")]);
    await Bun.sleep(150);
    expect(existsSync(join(dir, "om_1-1-slow.png"))).toBe(false);
    expect(statSync(join(dir, "om_1-1-slow.png.tmp")).size).toBe(2 * mib.byteLength);
    release();
    const out = await fetching;
    expect(out[0]!.path).toBe(join(dir, "om_1-1-slow.png"));
    expect(statSync(out[0]!.path).size).toBe(3 * mib.byteLength);
    expect(statSync(out[0]!.path).mode & 0o777).toBe(0o600);
    expect(readdirSync(dir)).toEqual(["om_1-1-slow.png"]);
  });

  test("a body with no declared size that runs past the cap is stopped as it crosses it, not read to its end; neither file is left", async () => {
    const mib = new Uint8Array(1024 * 1024).fill(7);
    let pulled = 0;
    const rest = fakeRest({
      flood: () =>
        new Response(
          new ReadableStream({
            async pull(controller) {
              pulled++;
              await Bun.sleep(10); // a megabyte every ten milliseconds: far more than the cap is on offer
              if (pulled <= 60) controller.enqueue(mib);
              else controller.close();
            },
          }),
          { headers: { "content-type": "image/png" } }, // no content-length
        ),
    });
    const dir = join(mkdtempSync(join(tmpdir(), "rlb-fetch-")), "inbox");
    const errors: string[] = [];
    const out = await createResourceFetcher({ rest, dir, onError: (m) => void errors.push(m) }).fetch("om_1", [ref("flood")]);
    expect(out).toEqual([]);
    expect(errors).toEqual([`${"flood"} 超过 ${MAX_RESOURCE_BYTES} 字节，跳过`]);
    expect(pulled).toBeLessThan(MAX_RESOURCE_BYTES / mib.byteLength + 10); // stopped within a few chunks of the cap, well short of the 60 on offer
    expect(readdirSync(dir)).toEqual([]); // neither the temporary file nor the target
  }, 30_000);

  test("a download gets the upload's minute, not a request's fifteen seconds", async () => {
    const timeouts: (number | undefined)[] = [];
    const rest = fakeRest({ k: () => new Response("x", { headers: { "content-type": "image/png" } }) });
    const plain = rest.get;
    rest.get = (path, timeoutMs) => {
      timeouts.push(timeoutMs);
      return plain(path);
    };
    const dir = join(mkdtempSync(join(tmpdir(), "rlb-fetch-")), "inbox");
    await createResourceFetcher({ rest, dir }).fetch("om_1", [ref("k")]);
    expect(timeouts).toEqual([60_000]);
  });
});

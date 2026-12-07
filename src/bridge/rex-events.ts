import type { StatusRecord } from "../types.ts";

/**
 * `rex events --all --json` prints NDJSON. Terminal events are wrapped twice:
 * session_event.payload.{session_id, event: block_event.payload.{block_id, name, payload}}.
 */
export type WatchEvent =
  | { type: "connected" }
  | { type: "disconnected" }
  | { type: "status"; sessionId: string; blockId: string; record: StatusRecord; reason: string }
  | { type: "removed"; sessionId: string; blockId: string; ids: string[] }
  | { type: "closed"; sessionId: string; blockId: string };

interface Json {
  [k: string]: unknown;
}

function asJson(v: unknown): Json | null {
  return v !== null && typeof v === "object" ? (v as Json) : null;
}

/** What `parseEventLine` can return: everything but the synthetic `connected` marker. */
export type ParsedEvent = Exclude<WatchEvent, { type: "connected" } | { type: "disconnected" }>;

/** Returns null for anything the bridge does not act on (client events, child records, noise). */
export function parseEventLine(line: string): ParsedEvent | null {
  const trimmed = line.trim();
  if (!trimmed) return null;
  let root: unknown;
  try {
    root = JSON.parse(trimmed);
  } catch {
    return null;
  }
  const top = asJson(root);
  if (!top || top.type !== "session_event") return null;
  const payload = asJson(top.payload);
  const event = payload && asJson(payload.event);
  const sessionId = payload?.session_id;
  if (!payload || !event || typeof sessionId !== "string") return null;

  if (event.type === "block_closed") {
    const blockId = asJson(event.payload)?.block_id;
    return typeof blockId === "string" ? { type: "closed", sessionId, blockId } : null;
  }
  if (event.type !== "block_event") return null;

  const outer = asJson(event.payload);
  const blockId = outer?.block_id;
  const name = outer?.name;
  if (!outer || typeof blockId !== "string" || typeof name !== "string") return null;
  const inner = asJson(outer.payload);

  if (name === "program_status_changed" && inner) {
    // Only the root record drives notifications; pi-subagents report under "subagents/<id>".
    if (inner.id !== "") return null;
    const record = asJson(inner.record);
    if (!record || typeof record.state !== "string") return null;
    return {
      type: "status",
      sessionId,
      blockId,
      record: record as unknown as StatusRecord,
      reason: typeof inner.reason === "string" ? inner.reason : "report",
    };
  }
  if (name === "program_status_removed" && inner && Array.isArray(inner.ids)) {
    const ids = (inner.ids as unknown[]).filter((i): i is string => typeof i === "string");
    if (!ids.includes("")) return null;
    return { type: "removed", sessionId, blockId, ids };
  }
  return null;
}

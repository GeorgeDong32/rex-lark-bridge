/**
 * A Feishu the tests own: the long-connection handshake, a WebSocket speaking the gateway's frame format,
 * and the REST endpoints the bridge uses. Every request is recorded and events are pushed by hand, so the
 * transport can be run against a script and compared with what it did before.
 */
interface WsClient {
  sendBinary(data: Uint8Array): void;
  close(): void;
}

export interface RecordedRequest {
  method: string;
  path: string;
  query: Record<string, string>;
  authorization: string | null;
  body: unknown;
}

export interface FakeChat {
  name?: string;
  chat_mode: "group" | "p2p" | "topic_group";
}

export interface FakeResource {
  contentType: string;
  bytes: Uint8Array;
}

export interface FakeFeishuOptions {
  /** Seconds between the client's pings, as the real gateway reports it (its reconnect settings are in seconds too). */
  pingInterval?: number;
}

export interface FakeFeishu {
  domain: string;
  requests: RecordedRequest[];
  chats: Map<string, FakeChat | { code: number; msg: string }>;
  resources: Map<string, FakeResource>;
  /** What `im.v1.message.get` lists for a merged forward: the messages it carries. */
  forwards: Map<string, unknown[]>;
  wsConnections(): number;
  /** One event to every connected client, as a data frame the way the gateway sends it. */
  push(event: unknown): void;
  pingsReceived(): number;
  /** Close every long connection, as a gateway restart does; the client is expected to find its way back. */
  dropConnections(): void;
  stop(): Promise<void>;
}

// ---- the gateway's frame format: protobuf, Frame { 1 SeqID, 2 LogID, 3 service, 4 method, 5 headers, 8 payload } ----
const varint = (n: number): number[] => {
  const out: number[] = [];
  let v = n >>> 0;
  while (v > 0x7f) {
    out.push((v & 0x7f) | 0x80);
    v >>>= 7;
  }
  out.push(v);
  return out;
};
const tag = (field: number, wire: number) => varint((field << 3) | wire);
const bytes = (s: string | Uint8Array) => (typeof s === "string" ? new TextEncoder().encode(s) : s);
const chunk = (field: number, payload: Uint8Array): number[] => [...tag(field, 2), ...varint(payload.length), ...payload];

/** A frame from the gateway: `method` 1 carries an event (or a card action), 0 a control message such as a pong. */
export function gatewayFrame(opts: { method: 0 | 1; headers?: Record<string, string>; payload?: string | Uint8Array }): Uint8Array {
  const out: number[] = [...tag(1, 0), ...varint(0), ...tag(2, 0), ...varint(0), ...tag(3, 0), ...varint(0), ...tag(4, 0), ...varint(opts.method)];
  for (const [key, value] of Object.entries(opts.headers ?? {})) {
    out.push(...chunk(5, Uint8Array.from([...chunk(1, bytes(key)), ...chunk(2, bytes(value))])));
  }
  if (opts.payload !== undefined) out.push(...chunk(8, bytes(opts.payload)));
  return Uint8Array.from(out);
}

class Cursor {
  private pos = 0;
  constructor(private readonly data: Uint8Array) {}
  get done(): boolean {
    return this.pos >= this.data.length;
  }
  varint(): number {
    let shift = 0;
    let value = 0;
    for (;;) {
      const b = this.data[this.pos++]!;
      value += (b & 0x7f) * 2 ** shift;
      if (!(b & 0x80)) return value;
      shift += 7;
    }
  }
  bytes(): Uint8Array {
    const len = this.varint();
    const out = this.data.slice(this.pos, this.pos + len);
    this.pos += len;
    return out;
  }
}

/** Just enough of a protobuf reader to get the headers of a frame the client sent (its pings). */
function readHeaders(data: Uint8Array): Record<string, string> {
  const headers: Record<string, string> = {};
  const c = new Cursor(data);
  while (!c.done) {
    const t = c.varint();
    const wire = t & 7;
    if (wire === 0) c.varint();
    else if (wire !== 2) break;
    else {
      const payload = c.bytes();
      if (t >>> 3 !== 5) continue;
      const h = new Cursor(payload);
      let key = "";
      let value = "";
      while (!h.done) {
        const ht = h.varint();
        const field = ht >>> 3;
        if ((ht & 7) === 0) h.varint();
        else {
          const text = new TextDecoder().decode(h.bytes());
          if (field === 1) key = text;
          else if (field === 2) value = text;
        }
      }
      headers[key] = value;
    }
  }
  return headers;
}

/** `im.message.receive_v1` as the gateway delivers it (event schema 2.0). */
export function messageEvent(msg: Record<string, unknown>, over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    schema: "2.0",
    header: { event_id: "e1", event_type: "im.message.receive_v1", token: "v", app_id: "cli_fake", tenant_key: "t", create_time: "1799000000000", ...over },
    event: {
      sender: { sender_id: { union_id: "on_u1", user_id: "u1", open_id: "ou_u1" }, sender_type: "user", tenant_key: "t" },
      message: {
        message_id: "om_1",
        root_id: "",
        parent_id: "",
        create_time: "1799000000000",
        update_time: "1799000000000",
        chat_id: "oc_chat",
        chat_type: "group",
        message_type: "text",
        content: JSON.stringify({ text: "hello" }),
        mentions: [],
        deleted: false,
        updated: false,
        ...msg,
      },
    },
  };
}

export async function startFakeFeishu(opts: FakeFeishuOptions = {}): Promise<FakeFeishu> {
  const requests: RecordedRequest[] = [];
  const clients = new Set<WsClient>();
  let pings = 0;
  let outId = 0;
  const reactions: { message_id: string; reaction_id: string; emoji_type: string }[] = [];

  const record = async (req: Request): Promise<RecordedRequest> => {
    const url = new URL(req.url);
    const contentType = req.headers.get("content-type") ?? "";
    let body: unknown = null;
    if (contentType.startsWith("application/json")) body = await req.json().catch(() => null);
    else if (contentType.startsWith("multipart/form-data")) {
      const form = await req.formData();
      body = {};
      for (const [key, value] of form.entries()) {
        const entry: unknown =
          typeof value === "string"
            ? value
            : {
                name: (value as File).name,
                type: (value as File).type,
                size: (value as File).size,
                text: await (value as File).text().catch(() => "<binary>"),
              };
        (body as Record<string, unknown>)[key] = entry;
      }
    } else if (req.method !== "GET" && req.method !== "DELETE") body = await req.text();
    const rec = { method: req.method, path: url.pathname, query: Object.fromEntries(url.searchParams), authorization: req.headers.get("authorization"), body };
    requests.push(rec);
    if (process.env.RL_LARK_TRACE) console.error(`[feishu] ${req.method} ${url.pathname}${url.search}`);
    return rec;
  };
  const json = (body: unknown) => Response.json(body);

  const rest = async (req: Request): Promise<Response> => {
    const r = await record(req);
    const p = r.path;
    if (p === "/callback/ws/endpoint") {
      return json({
        code: 0,
        msg: "success",
        data: {
          URL: `ws://127.0.0.1:${server.port}/ws?device_id=fake-device&service_id=7`,
          ClientConfig: { PingInterval: opts.pingInterval ?? 120, ReconnectCount: -1, ReconnectInterval: 1, ReconnectNonce: 0 },
        },
      });
    }
    if (p === "/open-apis/auth/v3/tenant_access_token/internal") return json({ code: 0, msg: "ok", tenant_access_token: "t-fake", expire: 7200 });
    if (p === "/open-apis/bot/v3/info")
      return json({ code: 0, msg: "ok", bot: { activate: "true", app_name: "FakeBot", avatar_url: "", ip_white_list: [], open_id: "ou_bot" } });
    const chat = p.match(/^\/open-apis\/im\/v1\/chats\/([^/]+)$/);
    if (chat) {
      const c = fake.chats.get(chat[1]!) ?? { name: `Group ${chat[1]}`, chat_mode: "group" };
      return json("code" in c ? c : { code: 0, msg: "ok", data: { name: c.name ?? "", chat_mode: c.chat_mode, chat_id: chat[1]! } });
    }
    const message = p.match(/^\/open-apis\/im\/v1\/messages\/([^/]+)$/);
    if (message && req.method === "GET") return json({ code: 0, msg: "ok", data: { items: fake.forwards.get(message[1]!) ?? [] } });
    const resource = p.match(/^\/open-apis\/im\/v1\/messages\/([^/]+)\/resources\/([^/]+)$/);
    if (resource) {
      const res = fake.resources.get(`${resource[1]}/${resource[2]}`) ??
        fake.resources.get(resource[2]!) ?? { contentType: "text/plain", bytes: new TextEncoder().encode("fake resource") };
      return new Response(res.bytes.buffer.slice(res.bytes.byteOffset, res.bytes.byteOffset + res.bytes.byteLength) as ArrayBuffer, {
        headers: { "content-type": res.contentType },
      });
    }
    if (p === "/open-apis/im/v1/files" || p === "/open-apis/im/v1/images") {
      return json({ code: 0, msg: "ok", data: { file_key: `file_key_${++outId}`, image_key: `img_key_${outId}` } });
    }
    const reaction = p.match(/^\/open-apis\/im\/v1\/messages\/([^/]+)\/reactions$/);
    if (reaction && req.method === "POST") {
      const reaction_id = `reaction_${++outId}`;
      reactions.push({ message_id: reaction[1]!, reaction_id, emoji_type: (r.body as { reaction_type: { emoji_type: string } }).reaction_type.emoji_type });
      return json({ code: 0, msg: "ok", data: { reaction_id } });
    }
    if (reaction && req.method === "GET") {
      const items = reactions.filter((x) => x.message_id === reaction[1] && x.emoji_type === r.query.reaction_type);
      return json({
        code: 0,
        msg: "ok",
        data: { items: items.map((x) => ({ ...x, operator: { operator_type: "app", operator_id: { open_id: "ou_bot" } } })), has_more: false },
      });
    }
    const unreact = p.match(/^\/open-apis\/im\/v1\/messages\/([^/]+)\/reactions\/([^/]+)$/);
    if (unreact && req.method === "DELETE") {
      const i = reactions.findIndex((x) => x.reaction_id === unreact[2]);
      if (i >= 0) reactions.splice(i, 1);
      return json({ code: 0, msg: "ok", data: {} });
    }
    const create = p.match(/^\/open-apis\/im\/v1\/messages(?:\/([^/]+)\/reply)?$/);
    if (create && req.method === "POST") {
      const id = `om_out_${++outId}`;
      return json({
        code: 0,
        msg: "ok",
        data: {
          message_id: id,
          root_id: create[1] ?? id,
          parent_id: create[1] ?? "",
          msg_type: "text",
          create_time: "1799000001000",
          update_time: "1799000001000",
          deleted: false,
          updated: false,
          chat_id: "oc_chat",
        },
      });
    }
    return json({ code: 0, msg: "ok", data: {} });
  };

  const server = Bun.serve({
    port: 0,
    async fetch(req) {
      if (new URL(req.url).pathname === "/ws") {
        if (server.upgrade(req)) return undefined as unknown as Response;
        return new Response("upgrade failed\n", { status: 500 });
      }
      return rest(req);
    },
    websocket: {
      open(ws) {
        clients.add(ws);
      },
      message(ws, message) {
        const data = typeof message === "string" ? new TextEncoder().encode(message) : new Uint8Array(message);
        if (readHeaders(data).inner?.includes("ping")) {
          pings++;
          ws.sendBinary(
            gatewayFrame({
              method: 0,
              headers: { type: "pong" },
              payload: JSON.stringify({ PingInterval: opts.pingInterval ?? 120, ReconnectCount: -1, ReconnectInterval: 1, ReconnectNonce: 0 }),
            }),
          );
        }
      },
      close(ws) {
        clients.delete(ws);
      },
    },
  });

  const fake: FakeFeishu = {
    domain: `http://127.0.0.1:${server.port}`,
    requests,
    chats: new Map(),
    resources: new Map(),
    forwards: new Map(),
    wsConnections: () => clients.size,
    push(event) {
      const frame = gatewayFrame({
        method: 1,
        headers: { type: "event", message_id: `m_${++outId}`, sum: "1", seq: "0", trace_id: "trace" },
        payload: JSON.stringify(event),
      });
      for (const ws of clients) ws.sendBinary(frame);
    },
    pingsReceived: () => pings,
    dropConnections() {
      for (const ws of clients) ws.close();
    },
    stop: async () => {
      await server.stop(true);
    },
  };
  return fake;
}

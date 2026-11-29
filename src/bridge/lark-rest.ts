/**
 * The one adapter that talks to Feishu's REST API directly. The Chat SDK adapter exposes which
 * resources a message carries but can neither download nor upload them, so those calls come here,
 * behind the single tenant-token cache the hand-written side of the bridge has. `appSecret` is seen
 * by this module and by the SDK, nowhere else.
 */
export type LarkDomain = "feishu" | "lark";

export interface LarkRest {
  /** `path` starts with "/open-apis/". The base and the bearer are the adapter's, so a token can only ever be sent to Feishu. */
  get(path: string): Promise<Response>;
  postForm(path: string, form: FormData): Promise<Response>;
  postJson(path: string, body: unknown): Promise<Response>;
  /** The bot as Feishu shows it (the app name), so `rex-lark bind` can name it. */
  botName(): Promise<string | undefined>;
}

export function createLarkRest(opts: { appId: string; appSecret: string; domain: LarkDomain }): LarkRest {
  const base = opts.domain === "lark" ? "https://open.larksuite.com" : "https://open.feishu.cn";
  let token: { value: string; expiresAt: number } | null = null;
  /** Tenant token with a one-minute safety margin. */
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
  const send = async (path: string, init: RequestInit): Promise<Response> =>
    fetch(`${base}${path}`, { ...init, headers: { ...init.headers, Authorization: `Bearer ${await tenantToken()}` } });

  const rest: LarkRest = {
    get: (path) => send(path, {}),
    postForm: (path, form) => send(path, { method: "POST", body: form }),
    postJson: (path, body) => send(path, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) }),
    async botName() {
      const body = (await (await rest.get("/open-apis/bot/v3/info")).json()) as { bot?: { app_name?: string } };
      return body.bot?.app_name || undefined;
    },
  };
  return rest;
}

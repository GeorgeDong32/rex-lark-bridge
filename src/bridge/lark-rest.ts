/**
 * The one adapter that talks to Feishu's REST API directly. `appSecret` is seen by this module and nowhere else.
 * Calls that start together while the token is missing share one token request; a call Feishu fails to answer
 * (no connection, 429, 5xx) is tried again with growing waits; a token Feishu no longer accepts is replaced and the
 * call made once more. A call that stalls is not retried: its timeout is the caller's answer.
 */
export type LarkDomain = "feishu" | "lark";

export interface LarkRest {
  /** `path` starts with "/open-apis/". The base and the bearer are the adapter's, so a token can only ever be sent to Feishu. */
  /** `signal` ends the request early, body included, on top of the time bound. */
  get(path: string, timeoutMs?: number, signal?: AbortSignal): Promise<Response>;
  postForm(path: string, form: FormData): Promise<Response>;
  postJson(path: string, body: unknown): Promise<Response>;
  delete(path: string): Promise<Response>;
  /** The bot as Feishu shows it (the app name), so `rex-lark bind` can name it. */
  botName(): Promise<string | undefined>;
}

/** Feishu answers well inside these; without a bound, one stalled call would hold a card, a reply or an upload for ever. */
export const REST_TIMEOUT_MS = { request: 15_000, upload: 60_000 };
/** The waits before the second, third and fourth try of a call Feishu failed to answer. */
export const REST_RETRY_WAITS_MS = [500, 1500, 4000];
/** Feishu's codes for a tenant token it rejects: one it never issued, and one that ran out. */
const DEAD_TOKEN_CODES = new Set([99991663, 99991664]);

export function createLarkRest(
  opts: { appId: string; appSecret: string; domain: LarkDomain },
  timeouts: { requestMs?: number; uploadMs?: number; retryWaitsMs?: number[] } = {},
): LarkRest {
  const base = /^https?:\/\//.test(opts.domain) ? opts.domain : opts.domain === "lark" ? "https://open.larksuite.com" : "https://open.feishu.cn";
  const requestMs = timeouts.requestMs ?? REST_TIMEOUT_MS.request;
  const uploadMs = timeouts.uploadMs ?? REST_TIMEOUT_MS.upload;
  const retryWaits = timeouts.retryWaitsMs ?? REST_RETRY_WAITS_MS;
  let token: { value: string; expiresAt: number } | null = null;
  let fetching: Promise<void> | null = null;

  async function fetchToken(): Promise<void> {
    const res = await fetch(`${base}/open-apis/auth/v3/tenant_access_token/internal`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ app_id: opts.appId, app_secret: opts.appSecret }),
      signal: AbortSignal.timeout(requestMs),
    });
    const body = (await res.json()) as { code?: number; tenant_access_token?: string; expire?: number };
    if (!body.tenant_access_token) throw new Error(`取 tenant_access_token 失败：${body.code ?? res.status}`);
    token = { value: body.tenant_access_token, expiresAt: Date.now() + (body.expire ?? 3600) * 1000 };
  }
  /** The tenant token, with a one-minute safety margin; one request serves everyone waiting for it. */
  function tenantToken(): Promise<string> {
    if (token && token.expiresAt > Date.now() + 60_000) return Promise.resolve(token.value);
    fetching ??= fetchToken().finally(() => {
      fetching = null;
    });
    return fetching.then(() => token!.value);
  }

  const wait = (tries: number): number => Math.round(retryWaits[tries]! * (1 + (Math.random() - 0.5) * 0.4));

  /**
   * `retriable` is false for an upload: a second attempt at a large body is the sender's decision.
   * A token Feishu rejects gets itself and the call one fresh try, and no more.
   */
  async function send(path: string, init: RequestInit, timeoutMs: number, retriable: boolean, freshToken = false, signal?: AbortSignal): Promise<Response> {
    for (let tries = 0; ; tries++) {
      let res: Response;
      try {
        res = await fetch(`${base}${path}`, {
          ...init,
          signal: signal ? AbortSignal.any([AbortSignal.timeout(timeoutMs), signal]) : AbortSignal.timeout(timeoutMs),
          headers: { ...init.headers, Authorization: `Bearer ${await tenantToken()}` },
        });
      } catch (err) {
        if (!retriable || tries >= retryWaits.length || !(err instanceof Error) || err.name !== "TypeError") throw err;
        await Bun.sleep(wait(tries));
        continue;
      }
      if (retriable && (res.status === 429 || res.status >= 500) && tries < retryWaits.length) {
        await Bun.sleep(wait(tries));
        continue;
      }
      if (!freshToken) {
        const code = (res.headers.get("content-type") ?? "").includes("json")
          ? (
              (await res
                .clone()
                .json()
                .catch(() => null)) as { code?: number } | null
            )?.code
          : undefined;
        if (res.status === 401 || (code !== undefined && DEAD_TOKEN_CODES.has(code))) {
          token = null;
          return send(path, init, timeoutMs, retriable, true);
        }
      }
      return res;
    }
  }

  const rest: LarkRest = {
    get: (path, timeoutMs = requestMs, signal) => send(path, {}, timeoutMs, true, false, signal),
    postForm: (path, form) => send(path, { method: "POST", body: form }, uploadMs, false),
    postJson: (path, body) => send(path, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) }, requestMs, true),
    delete: (path) => send(path, { method: "DELETE", headers: { "content-type": "application/json" }, body: "{}" }, requestMs, true),
    async botName() {
      const body = (await (await rest.get("/open-apis/bot/v3/info")).json()) as { bot?: { app_name?: string } };
      return body.bot?.app_name || undefined;
    },
  };
  return rest;
}

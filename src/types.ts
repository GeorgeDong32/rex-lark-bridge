/** Shared data shapes. Rex JSON is consumed as-is, so every field the CLI may omit is optional. */

export type ProgramState = "idle" | "working" | "done" | "blocked" | "error";

/** One OSC 7501 record as reported by Rex (`program_status` / `program_status_changed`). */
export interface StatusRecord {
  /** Absent for the root record; `payload.id` on events is `""` for root. */
  id?: string;
  state: string;
  kind?: string;
  app?: string;
  msg?: string;
  updated_at: string;
  owner?: { pid?: number; name?: string };
}

export interface ProgramStatus {
  records: StatusRecord[];
}

export interface SessionInfo {
  session_id: string;
  label: string;
}

export interface BlockInfo {
  block_id: string;
  label: string;
  flavor: string;
  window_id: string;
}

export interface ProcInfo {
  pid: number;
  name?: string;
  argv0?: string;
  cwd?: string;
}

export interface ProcessInfo {
  foreground: ProcInfo | null;
  child?: ProcInfo | null;
  ancestors?: ProcInfo[] | null;
}

type BindingBase = {
  /** The bot identity the chat is bound under. */
  profile: string;
  chat_id: string;
  label: string | null;
  bound_at: number;
};

/** A chat bound to a Rex block: inbound is typed into that tab. */
export interface InjectBinding extends BindingBase {
  mode: "inject";
  block_id: string;
  session_id: string;
  /** The tab's workspace (git root), for display. */
  path: string;
}

/** A chat bound to no tab: inbound is streamed to whichever process runs `rex-lark listen --chat`. */
export interface StreamBinding extends BindingBase {
  mode: "stream";
  block_id: null;
  session_id: null;
  path: "";
}

/** Where a chat's inbound goes: a Rex tab, or a stream a process reads. */
export type Binding = InjectBinding | StreamBinding;

/** One-time code from `rex-lark bind`, redeemed by `bind <code>` sent to the same profile's bot. */
export interface PendingBind {
  code: string;
  profile: string;
  mode: "inject" | "stream";
  block_id: string | null;
  session_id: string | null;
  path: string;
  label: string | null;
  created_at: number;
  expires_at: number;
}

export interface BlockStateRow {
  block_id: string;
  session_id: string;
  last_state: string | null;
  last_status_at: string | null;
  last_notified_at: string | null;
  updated_at: number;
}

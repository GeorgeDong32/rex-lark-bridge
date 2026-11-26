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

/** A Feishu chat bound to one Rex block: the tab that ran `rex-lark bind`. */
export interface Binding {
  chat_id: string;
  block_id: string;
  session_id: string;
  path: string;
  label: string | null;
  bound_at: number;
}

/** One-time code from `rex-lark bind`, redeemed by "@bot bind <code>". */
export interface PendingBind {
  code: string;
  block_id: string;
  session_id: string;
  path: string;
  label: string | null;
  created_at: number;
  expires_at: number;
}

export interface ThreadRow {
  block_id: string;
  session_id: string;
  block_label: string | null;
  chat_id: string;
  root_message_id: string;
  updated_at: number;
}

export interface BlockStateRow {
  block_id: string;
  session_id: string;
  last_state: string | null;
  last_status_at: string | null;
  last_notified_at: string | null;
  updated_at: number;
}

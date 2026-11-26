import type { ProgramState } from "../types.ts";
import { escapeLarkMarkdown, fenceSafe, stateEmoji } from "./capture-clean.ts";

/** Transport-neutral card description; `cards.tsx` and the dry-run console both render this. */
export interface CardSpec {
  title: string;
  subtitle?: string;
  paragraphs: string[];
  code?: string;
  note?: string;
}

export interface StatusCardInput {
  state: ProgramState;
  kind?: string;
  app?: string;
  msg?: string;
  workspace: string;
  blockLabel: string;
  blockId: string;
  tail: string[];
  omitted: number;
  hostLabel: string;
  time: string;
}

export function statusCard(i: StatusCardInput): CardSpec {
  const kind = i.kind ? ` · ${i.kind}` : "";
  const paragraphs: string[] = [];
  if (i.omitted > 0) paragraphs.push(`…已省略前 ${i.omitted} 行`);
  if (i.msg) {
    const who = i.app ? `**${escapeLarkMarkdown(i.app)}**：` : "";
    paragraphs.push(`${who}${escapeLarkMarkdown(i.msg)}`);
  }
  const tail = i.tail.length ? fenceSafe(i.tail.join("\n")) : "(屏幕为空)";
  return {
    title: `${stateEmoji(i.state)} ${i.state}${kind}`,
    subtitle: `${escapeLarkMarkdown(i.workspace)} · ${escapeLarkMarkdown(i.blockLabel || "shell")} · ${i.blockId}`,
    paragraphs,
    code: tail,
    note: `${escapeLarkMarkdown(i.hostLabel)} · ${i.time}`,
  };
}

export interface RootPostInput {
  workspace: string;
  blockLabel: string;
  blockId: string;
  sessionLabel: string;
  hostLabel: string;
}

export function rootPost(i: RootPostInput): CardSpec {
  return {
    title: `🧵 ${escapeLarkMarkdown(i.workspace)} · ${escapeLarkMarkdown(i.blockLabel || "shell")} (${i.blockId})`,
    subtitle: `session ${escapeLarkMarkdown(i.sessionLabel)}`,
    paragraphs: ["这个终端的 agent 状态会持续发在本线程；在群里 @机器人 回复文字即可注入到该终端。"],
    note: escapeLarkMarkdown(i.hostLabel),
  };
}

/** Plain-text projection for the dry-run console and for card `fallbackText`. */
export function specToText(spec: CardSpec): string {
  const out = [`${spec.title}${spec.subtitle ? `  —  ${spec.subtitle}` : ""}`];
  out.push(...spec.paragraphs);
  if (spec.code !== undefined) out.push("```", spec.code, "```");
  if (spec.note) out.push(spec.note);
  return out.join("\n");
}

export interface AgentMessageInput {
  kind: "reply" | "notify";
  text: string;
  workspace: string;
  blockLabel: string;
  blockId: string;
  hostLabel: string;
  time: string;
}

/** Agent-authored text (`rex-lark reply` / `notify`): passed through as Lark markdown, not escaped. */
export function agentMessageCard(i: AgentMessageInput): CardSpec {
  const emoji = i.kind === "reply" ? "💬" : "📢";
  return {
    title: `${emoji} ${i.kind === "reply" ? "回复" : "通知"}`,
    subtitle: `${escapeLarkMarkdown(i.workspace)} · ${escapeLarkMarkdown(i.blockLabel || "agent")} · ${i.blockId}`,
    paragraphs: [i.text.trim() || "(空)"],
    note: `${escapeLarkMarkdown(i.hostLabel)} · ${i.time}`,
  };
}

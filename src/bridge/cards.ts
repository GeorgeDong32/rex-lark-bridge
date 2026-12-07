import type { ProgramState } from "../types.ts";
import { escapeLarkMarkdown, fenceSafe, stateEmoji } from "./capture-clean.ts";

/** Transport-neutral card description; `cardMessage` renders it for Feishu, the dry-run console renders it as text. */
export interface CardSpec {
  /** Optional; the body leads when there is nothing to say in a header. */
  title?: string;
  paragraphs: string[];
  code?: string;
  /** Provenance (host, time, workspace, terminal) rendered last as a quote so it stays out of the way. */
  footer?: string;
}

/** `> …` blockquote: supported by card JSON 2.0 markdown, drawn muted. */
export function footerQuote(parts: string[]): string {
  return `> ${parts.map(escapeLarkMarkdown).join(" · ")}`;
}

export interface Provenance {
  workspace: string;
  blockLabel: string;
  blockId: string;
  hostLabel: string;
  time: string;
}

/** `{workspace} · {terminal}-{short id} on {device} · {time}` */
export function provenanceFooter(i: Provenance): string {
  return footerQuote([i.workspace, `${i.blockLabel || "shell"}-${i.blockId} on ${i.hostLabel}`, i.time]);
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
    paragraphs,
    code: tail,
    footer: provenanceFooter(i),
  };
}

/** Short top-level notice (e.g. the bound terminal exited). */
export function noticeCard(i: Provenance & { emoji: string; text: string }): CardSpec {
  return {
    title: `${i.emoji} ${escapeLarkMarkdown(i.text)}`,
    paragraphs: [],
    footer: provenanceFooter(i),
  };
}

/** Plain-text projection for the dry-run console and for card `fallbackText`. */
export function specToText(spec: CardSpec): string {
  const out = spec.title ? [spec.title] : [];
  out.push(...spec.paragraphs);
  if (spec.code !== undefined) out.push("```", spec.code, "```");
  if (spec.footer) out.push(spec.footer);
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

/**
 * Agent-authored text (`rex-lark reply` / `notify`): the text leads, passed through as Lark markdown;
 * `notify` keeps a one-word header so a proactive message is distinguishable from an answer.
 */
export function agentMessageCard(i: AgentMessageInput): CardSpec {
  return {
    title: i.kind === "notify" ? "📢 通知" : undefined,
    paragraphs: [i.text.trim() || "(空)"],
    footer: provenanceFooter(i),
  };
}

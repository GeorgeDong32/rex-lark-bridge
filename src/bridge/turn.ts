/**
 * Who started the turn in a tab, and whether its end deserves a Done card. The Bridge reports what
 * happened (a line landed, the agent posted, a broadcast was acknowledged, work started) and asks one
 * question when the turn ends; the rule lives here and nowhere else.
 */
export interface TurnOptions {
  /** A `working` that starts this soon after an injection counts as a Feishu-started turn. */
  remoteTurnWindowMs: number;
  /** Skip the Done when the agent already posted a reply or notice this recently: no stacked cards. */
  doneSuppressAfterReplyMs: number;
  now?: () => number;
}

export type DoneVerdict = { send: true } | DoneSkip;
export type DoneSkip = { send: false; reason: string };

interface TurnState {
  injectedAt?: number;
  agentPostedAt?: number;
  origin?: "remote" | "local";
  /** The next Done is just the acknowledgement of a monitor broadcast. */
  ack: boolean;
}

export interface Turns {
  /** A line landed in the tab: from Feishu, a broadcast, or `rex-lark send`. */
  injected(blockId: string): void;
  /** The agent posted a reply or notice into its group. */
  agentPosted(blockId: string): void;
  /** The tab was idle when told the user left: its next Done is the acknowledgement, mute it. */
  acknowledged(blockId: string): void;
  /** That line did not land after all: the next Done is a real one. */
  notAcknowledged(blockId: string): void;
  /** The tab entered `working`: decide who started this turn. */
  started(blockId: string): void;
  /** The turn ended. `monitorOn` is the machine-wide switch that also lets locally started turns through. */
  finished(blockId: string, monitorOn: boolean): DoneVerdict;
  /** The tab is gone or unbound. */
  drop(blockId: string): void;
}

export function createTurns(opts: TurnOptions): Turns {
  const now = opts.now ?? Date.now;
  const turns = new Map<string, TurnState>();
  const of = (blockId: string): TurnState => {
    let t = turns.get(blockId);
    if (!t) {
      t = { ack: false };
      turns.set(blockId, t);
    }
    return t;
  };
  return {
    injected: (blockId) => void (of(blockId).injectedAt = now()),
    agentPosted: (blockId) => void (of(blockId).agentPostedAt = now()),
    acknowledged: (blockId) => void (of(blockId).ack = true),
    notAcknowledged: (blockId) => void (of(blockId).ack = false),
    started(blockId) {
      const t = of(blockId);
      t.origin = t.injectedAt !== undefined && now() - t.injectedAt < opts.remoteTurnWindowMs ? "remote" : "local";
    },
    finished(blockId, monitorOn) {
      const t = of(blockId);
      if (t.ack) {
        t.ack = false;
        return { send: false, reason: "广播触发的确认轮，跳过 done" };
      }
      // Locally started turn while the user is at the machine: no Done. Feishu-started turns always
      // get one; `monitor on` (machine-wide, set when leaving) adds the local ones.
      if ((t.origin ?? "local") === "local" && !monitorOn) return { send: false, reason: "本地发起的轮次结束，未开 monitor，跳过 done" };
      // The agent just spoke in the group; a Done right behind it is noise.
      if (t.agentPostedAt !== undefined && now() - t.agentPostedAt < opts.doneSuppressAfterReplyMs) {
        return { send: false, reason: "刚发过 reply/notify，跳过 done" };
      }
      return { send: true };
    },
    drop: (blockId) => void turns.delete(blockId),
  };
}

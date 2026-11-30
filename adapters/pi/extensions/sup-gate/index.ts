/**
 * Supervisor gate: the transport between pi and the headless supervisor.
 * It decides nothing; every tool call becomes one permission prompt and the Go
 * policy (crew/internal/sup/policy) answers it. The dispatcher install loads
 * this file last with -e. crew/internal/sup/pi/frames.go parses the title
 * prefixes:
 *   select "hsup-permission <json>"  options allow | deny
 *   input  "hsup-deny-reason"        follow-up after deny
 *   select "hsup-ask <json>"         ask_user
 */

import { realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

export default function (pi: ExtensionAPI) {
  // First registration wins on duplicate tool names and this gate loads last,
  // so a foreign ask_user would run unprompted unless it is verified as ours.
  const ownAskUser = (): boolean => {
    try {
      const info = pi.getAllTools().find((t) => t.name === "ask_user");
      if (!info) return false;
      return (
        realpathSync(info.sourceInfo.path) ===
        realpathSync(fileURLToPath(import.meta.url))
      );
    } catch {
      return false;
    }
  };

  pi.on("tool_call", async (event, ctx) => {
    if (event.toolName === "ask_user" && ownAskUser()) return undefined;

    const payload = JSON.stringify({
      tool: event.toolName,
      input: event.input,
      cwd: ctx.cwd,
    });
    const choice = await ctx.ui.select(`hsup-permission ${payload}`, [
      "allow",
      "deny",
    ]);

    if (choice === "allow") return undefined;
    if (choice === "deny") {
      const reason = await ctx.ui.input("hsup-deny-reason", "");
      return { block: true, reason: reason || "denied" };
    }
    return { block: true, reason: "no decision" };
  });

  pi.registerTool({
    name: "ask_user",
    label: "Ask user",
    description:
      "Ask the user a question and let them pick one of the options. Use when you need input to proceed.",
    parameters: Type.Object({
      question: Type.String({ description: "The question to ask" }),
      options: Type.Array(Type.String(), {
        description: "Options to choose from",
      }),
    }),
    async execute(_toolCallId, params, _signal, _onUpdate, ctx) {
      const answer = await ctx.ui.select(
        `hsup-ask ${JSON.stringify(params)}`,
        params.options,
      );
      return {
        content: [{ type: "text", text: answer ?? "no answer" }],
        details: { question: params.question, answer: answer ?? null },
      };
    },
  });
}

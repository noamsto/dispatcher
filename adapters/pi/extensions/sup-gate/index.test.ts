import { test } from "node:test";
import assert from "node:assert/strict";
import gate from "./index.ts";

type Handler = (event: unknown, ctx: unknown) => Promise<unknown>;

function setup(selectAnswer?: string, inputAnswer?: string) {
  let handler: Handler | undefined;
  let tool: any;
  const pi = {
    on(name: string, h: Handler) {
      assert.equal(name, "tool_call");
      handler = h;
    },
    registerTool(t: unknown) {
      tool = t;
    },
  };
  gate(pi as never);
  const selects: { title: string; options: string[] }[] = [];
  const inputs: { title: string; placeholder: string }[] = [];
  const ctx = {
    cwd: "/work/tree",
    ui: {
      async select(title: string, options: string[]) {
        selects.push({ title, options });
        return selectAnswer;
      },
      async input(title: string, placeholder: string) {
        inputs.push({ title, placeholder });
        return inputAnswer;
      },
    },
  };
  const call = (toolName: string, input: unknown) =>
    handler!({ toolName, input }, ctx);
  return { call, tool, ctx, selects, inputs };
}

const tools: [string, Record<string, unknown>][] = [
  ["bash", { command: "ls -la" }],
  ["read", { path: "/etc/hosts" }],
  ["write", { path: "a.txt", content: "x" }],
  ["edit", { path: "a.txt", edits: [] }],
  ["ls", { path: "." }],
  ["grep", { pattern: "x", path: "src" }],
  ["find", { pattern: "*.go" }],
  ["fetch_content", { url: "https://example.com" }],
  ["mcp__srv__tool", { a: 1 }],
  ["some_unknown_tool", { z: [1, 2] }],
];

for (const [name, input] of tools) {
  test(`${name} asks exactly one permission select`, async () => {
    const t = setup("allow");
    assert.equal(await t.call(name, input), undefined);
    assert.equal(t.selects.length, 1);
    const { title, options } = t.selects[0];
    assert.ok(title.startsWith("hsup-permission "));
    assert.deepEqual(options, ["allow", "deny"]);
    assert.deepEqual(JSON.parse(title.slice("hsup-permission ".length)), {
      tool: name,
      input,
      cwd: "/work/tree",
    });
    assert.equal(t.inputs.length, 0);
  });
}

test("ask_user tool_call is not gated", async () => {
  const t = setup("allow");
  assert.equal(
    await t.call("ask_user", { question: "q", options: ["a"] }),
    undefined,
  );
  assert.equal(t.selects.length, 0);
});

test("ask_user execute asks one hsup-ask select", async () => {
  const t = setup("b");
  assert.equal(t.tool.name, "ask_user");
  const params = { question: "which?", options: ["a", "b"] };
  const res = await t.tool.execute("id", params, undefined, undefined, t.ctx);
  assert.equal(t.selects.length, 1);
  assert.equal(t.selects[0].title, `hsup-ask ${JSON.stringify(params)}`);
  assert.deepEqual(t.selects[0].options, ["a", "b"]);
  assert.deepEqual(res, {
    content: [{ type: "text", text: "b" }],
    details: { question: "which?", answer: "b" },
  });
});

test("ask_user execute without an answer", async () => {
  const t = setup(undefined);
  const res = await t.tool.execute(
    "id",
    { question: "q", options: ["a"] },
    undefined,
    undefined,
    t.ctx,
  );
  assert.deepEqual(res, {
    content: [{ type: "text", text: "no answer" }],
    details: { question: "q", answer: null },
  });
});

test("deny blocks with the given reason", async () => {
  const t = setup("deny", "too risky");
  assert.deepEqual(await t.call("bash", { command: "rm x" }), {
    block: true,
    reason: "too risky",
  });
  assert.deepEqual(t.inputs, [{ title: "hsup-deny-reason", placeholder: "" }]);
});

test("deny with an empty reason blocks as denied", async () => {
  const t = setup("deny", "");
  assert.deepEqual(await t.call("bash", { command: "rm x" }), {
    block: true,
    reason: "denied",
  });
  assert.equal(t.inputs.length, 1);
});

for (const answer of [undefined, "allow_once"]) {
  test(`${String(answer)} blocks with no decision`, async () => {
    const t = setup(answer);
    assert.deepEqual(await t.call("write", { path: "a" }), {
      block: true,
      reason: "no decision",
    });
    assert.equal(t.inputs.length, 0);
  });
}

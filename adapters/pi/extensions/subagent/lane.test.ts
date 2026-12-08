import { test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readdirSync } from "node:fs";
import { isReviewAgent, laneChoice } from "./lane.ts";

const PINNED = "openrouter/@preset/ds-flash-1017:max";
const REVIEW = "openrouter/@preset/ds-flash-1017:max";
const lane = (model: string) => ({ DISPATCHER_PI_SUBAGENT_MODEL: model });
const choose = (pinned: string | undefined, env: Record<string, string | undefined>) => laneChoice("execute", pinned, env);

test("no lane keeps the pinned OpenRouter model", () => {
	assert.deepEqual(choose(PINNED, {}), { model: PINNED, pinned: true });
	assert.deepEqual(choose(PINNED, lane("")), { model: PINNED, pinned: true });
});

test("a lane replaces the pinned model and its thinking suffix", () => {
	assert.deepEqual(choose(PINNED, lane("anthropic/claude-sonnet-5-5")), { model: "anthropic/claude-sonnet-5-5", pinned: false });
	assert.deepEqual(choose("openrouter/@preset/ds-flash-1017:low", lane("lemonade/qwen3-coder:30b")), {
		model: "lemonade/qwen3-coder:30b",
		pinned: false,
	});
});

test("an unpinned or non-OpenRouter model is left alone", () => {
	assert.deepEqual(choose(undefined, lane("anthropic/claude-sonnet-5-5")), { model: undefined, pinned: false });
	assert.deepEqual(choose("anthropic/claude-opus-5-5", lane("google/gemini-4-argon")), {
		model: "anthropic/claude-opus-5-5",
		pinned: true,
	});
});

const withReview = { ...lane("lemonade/qwen3-coder:30b"), DISPATCHER_PI_REVIEW_MODEL: REVIEW };

test("reviewers and critics take the review model and keep its own thinking", () => {
	for (const name of ["go-reviewer", "repo-reviewer", "plan-critic", "spec-critic", "refuter"]) {
		assert.deepEqual(laneChoice(name, PINNED, withReview), { model: REVIEW, pinned: true }, name);
	}
});

test("execute and test-runner agents keep the lane swap beside a review model", () => {
	for (const name of ["execute", "execute-light", "execute-escalated", "test-runner"]) {
		assert.deepEqual(laneChoice(name, PINNED, withReview), { model: "lemonade/qwen3-coder:30b", pinned: false }, name);
	}
});

test("an unset or empty review model changes nothing", () => {
	for (const env of [lane("lemonade/q"), { ...lane("lemonade/q"), DISPATCHER_PI_REVIEW_MODEL: "" }]) {
		assert.deepEqual(laneChoice("go-reviewer", PINNED, env), { model: "lemonade/q", pinned: false });
	}
});

// The roster classification is by name, so a new agent must be placed here.
// The suite runs flat in the nix sandbox, where the flake copies the roster to ./agents.
const AGENTS = [new URL("./agents/", import.meta.url), new URL("../../agents/", import.meta.url)].find((u) => existsSync(u));
const LANE_AGENTS = ["execute", "execute-light", "execute-escalated", "test-runner"];

test("every roster agent is classified as lane or review", () => {
	assert.ok(AGENTS, "adapters/pi/agents not found");
	const names = readdirSync(AGENTS)
		.filter((f) => f.endsWith(".md"))
		.map((f) => f.slice(0, -3));
	assert.ok(names.length > 0);
	for (const name of names) {
		assert.equal(isReviewAgent(name), !LANE_AGENTS.includes(name), name);
	}
});

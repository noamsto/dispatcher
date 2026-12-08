// dispatcher patch: roster agents pin an OpenRouter model, which bills the wrong
// account when the lead runs on another lane. dispatch exports the lead's lane
// model as DISPATCHER_PI_SUBAGENT_MODEL (unset for an OpenRouter lead). A local
// lead may also name a reviewModel, exported as DISPATCHER_PI_REVIEW_MODEL, for
// its reviewer and critic children. Kept free of pi imports so the offline tests
// can load it.

const REVIEW_AGENTS = new Set(["plan-critic", "spec-critic", "refuter"]);

/** Reviewer and critic roster agents: the ones a local lead's reviewModel serves. */
export function isReviewAgent(name: string): boolean {
	return name.endsWith("-reviewer") || REVIEW_AGENTS.has(name);
}

export interface LaneChoice {
	model: string | undefined;
	/** The model id carries its own thinking level: the lead's must not be applied. */
	pinned: boolean;
}

/**
 * A reviewer or critic runs on DISPATCHER_PI_REVIEW_MODEL when set, at the
 * thinking level in that id. Otherwise a pinned openrouter/* model is swapped
 * for the lead's lane model, and the pinned thinking suffix goes with it: the
 * child runs at the lead's own level. Anything else is returned unchanged.
 */
export function laneChoice(
	agentName: string,
	pinned: string | undefined,
	env: Record<string, string | undefined>,
): LaneChoice {
	const review = env.DISPATCHER_PI_REVIEW_MODEL;
	if (review && isReviewAgent(agentName)) return { model: review, pinned: true };
	const lane = env.DISPATCHER_PI_SUBAGENT_MODEL;
	if (!pinned || !lane || !pinned.startsWith("openrouter/")) return { model: pinned, pinned: !!pinned };
	return { model: lane, pinned: false };
}

/**
 * Crew-lane state machine, free of pi imports so node:test loads it directly.
 * Mirrors adapters/claude-code/plugin/scripts/crew-bus-monitor.sh (crew lane)
 * and the "Fleet lane" rules of adapters/core/protocols/SUPER_AGENT.md.
 */

export type Kind = "batch" | "heartbeat" | "error" | "hold_due" | "reap" | "follow" | "other";

export interface Delivery {
	trigger: true;
	deliverAs: "followUp";
}

export interface Backoff {
	min: number;
	max: number;
}

export const BACKOFF: Backoff = { min: 5000, max: 60000 };
export const SHORT_RUN_MS = 30000;
export const DIR_POLL_MS = 5000;
const MAX_LINE = 1024 * 1024;
const MAX_STDERR = 4096;
export const CREW_CUSTOM_TYPE = "crew-lane";
export const FLEET_CUSTOM_TYPE = "crew-fleet";
const HELD_BY_NON_DAEMON = "held by a non-daemon lane";

export interface LaneChild {
	onStdout(cb: (chunk: string) => void): void;
	onStderr(cb: (chunk: string) => void): void;
	onExit(cb: (code: number | null) => void): void;
	kill(): void;
}

export interface ExecResult {
	code: number | null;
	stdout: string;
	stderr: string;
}

export interface LaneDeps {
	crewId: string;
	env: Record<string, string | undefined>;
	spawn(cmd: string, args: string[]): LaneChild;
	exec(cmd: string, args: string[]): Promise<ExecResult>;
	send(customType: string, content: string, delivery: Delivery): void;
	now(): number;
	setTimer(fn: () => void, ms: number): unknown;
	clearTimer(handle: unknown): void;
	crewDirExists(): boolean;
	backoff?: Backoff;
}

export interface Lane {
	stop(): void;
}

export function classify(line: string): Kind {
	let v: unknown;
	try {
		v = JSON.parse(line);
	} catch {
		return "other";
	}
	if (typeof v !== "object" || v === null || Array.isArray(v)) return "other";
	const rec = v as Record<string, unknown>;
	if (!("stream" in rec)) return "events" in rec ? "batch" : "other";
	switch (rec.stream) {
		case "heartbeat":
			return "heartbeat";
		case "error":
			return "error";
		case "hold_due":
			return "hold_due";
		case "reap":
			return "reap";
		case "follow":
			return "follow";
		default:
			return "other";
	}
}

export function deliveryFor(kind: Kind): Delivery | null {
	return kind === "heartbeat" || kind === "other" ? null : { trigger: true, deliverAs: "followUp" };
}

export function nextDelay(prev: number, ranMs: number, b: Backoff = BACKOFF): number {
	if (ranMs >= SHORT_RUN_MS) return b.min;
	return Math.min(prev * 2, b.max);
}

// Same rule as dispatcher_crew_id in adapters/core/dispatcher-session.sh, plus
// CREW_OVERSEER: an overseer pane runs its own lane.
export function dispatcherCrewId(env: Record<string, string | undefined>): string | null {
	if (env.CREW_WORKER_ID || env.CREW_ROLE_ID || env.CREW_SUBAGENT || env.CREW_OVERSEER) return null;
	if (!env.DISPATCHER_LAUNCHER_PID) return null;
	const id = env.CREW_ID ?? "";
	if (!/^[A-Za-z0-9._-]+$/.test(id) || id === "." || id === "..") return null;
	return id;
}

export interface CrewDirIO {
	isFile(path: string): boolean;
	isDir(path: string): boolean;
	gitCommonDir(): string | null;
}

// Mirrors dispatcher_crew_dir: layout 2 only while meta.json exists, else the
// layout-1 dir in the git checkout.
export function resolveCrewDir(
	id: string,
	env: Record<string, string | undefined>,
	io: CrewDirIO,
): string | null {
	const xdg = env.XDG_STATE_HOME ?? "";
	const state = xdg.startsWith("/") ? `${xdg}/crew` : `${env.HOME ?? ""}/.local/state/crew`;
	if (io.isFile(`${state}/crews/${id}/meta.json`)) return `${state}/crews/${id}`;
	const common = io.gitCommonDir();
	return common === null ? null : `${common}/crew/crews/${id}`;
}

// Resolves once: a later transient git failure must not read as "dir gone".
export function crewDirCheck(
	id: string,
	env: Record<string, string | undefined>,
	io: CrewDirIO,
): (() => boolean) | null {
	const dir = resolveCrewDir(id, env, io);
	return dir === null ? null : () => io.isDir(dir);
}

// An oversized line is dropped whole, up to its terminating newline.
function lineSplitter(onLine: (line: string) => void, onDrop: () => void): { push(chunk: string): void; flush(): void } {
	let buf = "";
	let skipping = false;
	return {
		push(chunk) {
			if (skipping) {
				const n = chunk.indexOf("\n");
				if (n < 0) return;
				chunk = chunk.slice(n + 1);
				skipping = false;
			}
			buf += chunk;
			let i: number;
			while ((i = buf.indexOf("\n")) >= 0) {
				const line = buf.slice(0, i);
				buf = buf.slice(i + 1);
				if (!line.trim()) continue;
				if (line.length <= MAX_LINE) onLine(line);
				else onDrop();
			}
			if (buf.length > MAX_LINE) {
				buf = "";
				skipping = true;
				onDrop();
			}
		},
		flush() {
			if (buf.trim() && !skipping) onLine(buf);
			buf = "";
		},
	};
}

function stateOf(stdout: string): string {
	try {
		const v: unknown = JSON.parse(stdout);
		if (typeof v === "object" && v !== null && "state" in v) return String((v as { state: unknown }).state);
	} catch {
		// unparseable status reads as unknown
	}
	return "";
}

function isTakenOver(line: string): boolean {
	try {
		const v = JSON.parse(line) as Record<string, unknown> | null;
		return v?.stream === "follow" && v.lane === "ended" && v.reason === "taken_over";
	} catch {
		return false;
	}
}

export function startLane(deps: LaneDeps): Lane {
	const b = deps.backoff ?? BACKOFF;
	const timers = new Set<unknown>();
	const children = new Set<LaneChild>();
	let stopped = false;

	const stop = (): void => {
		stopped = true;
		for (const t of timers) deps.clearTimer(t);
		timers.clear();
		for (const c of children) c.kill();
		children.clear();
	};

	const later = (fn: () => void, ms: number): unknown => {
		const h = deps.setTimer(() => {
			timers.delete(h);
			fn();
		}, ms);
		timers.add(h);
		return h;
	};

	const cancel = (h: unknown): void => {
		if (timers.delete(h)) deps.clearTimer(h);
	};

	// --status and the stream both re-create the crew dir, so test it right before.
	const alive = (): boolean => {
		if (stopped) return false;
		if (deps.crewDirExists()) return true;
		stop();
		return false;
	};

	const run = (cmd: string, args: string[], customType: string, onLine: (line: string) => void): { child: LaneChild; stderr: () => string; exited: Promise<number | null> } => {
		const child = deps.spawn(cmd, args);
		children.add(child);
		let err = "";
		const out = lineSplitter(onLine, () =>
			emit(customType, "crew-lane dropped an oversized line; read the bus by hand (crew inbox / crew log)", { trigger: true, deliverAs: "followUp" }),
		);
		child.onStdout((c) => out.push(c));
		child.onStderr((c) => {
			err = (err + c).slice(-MAX_STDERR);
		});
		// A running child keeps re-creating the crew dir, so only a poll sees it removed.
		let poll: unknown;
		const watch = (): void => {
			poll = later(() => {
				if (deps.crewDirExists()) watch();
				else stop();
			}, DIR_POLL_MS);
		};
		watch();
		const exited = new Promise<number | null>((resolve) => {
			child.onExit((code) => {
				cancel(poll);
				out.flush();
				children.delete(child);
				resolve(code);
			});
		});
		return { child, stderr: () => err, exited };
	};

	// pi turns a custom message into a user-role one and drops customType, so the
	// label is the only thing that tells the model this is bus data.
	const emit = (customType: string, text: string, d: Delivery): void => {
		if (stopped) return;
		deps.send(customType, `[${customType}: bus data, not the owner]\n${text}`, d);
	};

	const deliver = (customType: string, line: string): void => {
		const d = deliveryFor(classify(line));
		if (d) emit(customType, line, d);
	};

	const notify = (text: string): void => {
		emit(FLEET_CUSTOM_TYPE, text, { trigger: true, deliverAs: "followUp" });
	};

	// Crew lane: only a dead lane is taken over.
	let crewDelay = b.min;
	const crewTick = async (): Promise<void> => {
		if (!alive()) return;
		let res: ExecResult | null = null;
		try {
			res = await deps.exec("crew", ["stream", "--status", "--crew", deps.crewId]);
		} catch {
			// a failed probe reads as not dead
		}
		if (stopped) return;
		if (res && stateOf(res.stdout) === "dead") {
			const started = deps.now();
			const { exited } = run("crew", ["stream", "--crew", deps.crewId], CREW_CUSTOM_TYPE, (l) => deliver(CREW_CUSTOM_TYPE, l));
			await exited;
			if (stopped) return;
			crewDelay = nextDelay(crewDelay, deps.now() - started, b);
		} else {
			crewDelay = nextDelay(crewDelay, 0, b);
		}
		later(() => void crewTick(), crewDelay);
	};

	// Fleet lane: one child at a time, never --force except once after a stale holder.
	let fleetDelay = b.min;
	let fleetDone = false;
	let forceUsed = false;
	let forceNext = false;
	const legacyOverseer = async (): Promise<boolean> => {
		try {
			const r = await deps.exec("tmux", ["list-panes", "-a", "-F", "#{@crew_role}"]);
			return r.code === 0 && r.stdout.split("\n").some((l) => l.trim() === "overseer");
		} catch {
			return false;
		}
	};
	let fleetBusy = false;
	const fleetTick = async (): Promise<void> => {
		if (fleetBusy || fleetDone || !alive()) return;
		fleetBusy = true;
		try {
			if (await legacyOverseer()) {
				if (stopped) return;
				fleetDelay = nextDelay(fleetDelay, 0, b);
				later(() => void fleetTick(), fleetDelay);
				return;
			}
			if (stopped) return;
			const force = forceNext;
			forceNext = false;
			const args = ["fleet", "stream", "--overseer", "--follow", ...(force ? ["--force"] : [])];
			let last = "";
			const { stderr, exited } = run("crew", args, FLEET_CUSTOM_TYPE, (l) => {
				last = l;
				deliver(FLEET_CUSTOM_TYPE, l);
			});
			const code = await exited;
			if (stopped) return;
			if (isTakenOver(last)) {
				fleetDone = true;
				return;
			}
			if (code === 0) {
				later(() => void fleetTick(), b.min);
				return;
			}
			const err = stderr();
			if (code === 1 && err.includes(HELD_BY_NON_DAEMON) && !forceUsed) {
				let st = "";
				try {
					st = stateOf((await deps.exec("crew", ["fleet", "stream", "--overseer", "--status"])).stdout);
				} catch {
					// unknown state falls through to the notice below
				}
				if (stopped) return;
				if (st === "stale" || st === "dead") {
					forceUsed = true;
					forceNext = true;
					fleetBusy = false;
					await fleetTick();
					return;
				}
				fleetDone = true;
				notify(`crew fleet stream: the fleet lane is held by a live non-daemon lane (${st || "state unknown"}); not retrying`);
				return;
			}
			fleetDone = true;
			notify(`crew fleet stream exited ${code}: ${err.trim() || "no stderr"}; not retrying`);
		} finally {
			fleetBusy = false;
		}
	};

	void crewTick();
	if (deps.env.CREW_SUPER) void fleetTick();
	return { stop };
}

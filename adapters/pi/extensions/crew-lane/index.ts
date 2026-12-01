/**
 * Crew lane for a pi dispatcher: keeps `crew stream` (and, under CREW_SUPER,
 * `crew fleet stream --overseer --follow`) running and pushes each line into the
 * session as a `crew-lane` / `crew-fleet` message that triggers a turn, so the
 * dispatcher never parks. No-op outside a dispatcher session.
 */

import { execFile, execFileSync, spawn } from "node:child_process";
import { statSync } from "node:fs";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import {
	crewDirCheck,
	dispatcherCrewId,
	startLane,
	type CrewDirIO,
	type Delivery,
	type Lane,
	type LaneChild,
} from "./lane.ts";

const io: CrewDirIO = {
	isFile: (p) => statSync(p, { throwIfNoEntry: false })?.isFile() ?? false,
	isDir: (p) => statSync(p, { throwIfNoEntry: false })?.isDirectory() ?? false,
	gitCommonDir: () => {
		try {
			return execFileSync("git", ["rev-parse", "--path-format=absolute", "--git-common-dir"], {
				encoding: "utf8",
				stdio: ["ignore", "pipe", "ignore"],
			}).trim();
		} catch {
			return null;
		}
	},
};

function spawnChild(cmd: string, args: string[]): LaneChild {
	const proc = spawn(cmd, args, { stdio: ["ignore", "pipe", "pipe"] });
	proc.stdout.setEncoding("utf8");
	proc.stderr.setEncoding("utf8");
	return {
		onStdout: (cb) => void proc.stdout.on("data", cb),
		onStderr: (cb) => void proc.stderr.on("data", cb),
		onExit: (cb) => {
			// a failed spawn emits error and never close; both end the child
			proc.once("error", () => cb(null));
			proc.once("close", (code) => cb(code));
		},
		kill: () => void proc.kill("SIGTERM"),
	};
}

export default function (pi: ExtensionAPI) {
	const crewId = dispatcherCrewId(process.env);
	if (crewId === null) return;

	let lane: Lane | null = null;
	const stop = (): void => {
		lane?.stop();
		lane = null;
	};

	const send = (customType: string, content: string, d: Delivery): void => {
		try {
			pi.sendMessage({ customType, content, display: true }, { triggerTurn: d.trigger, deliverAs: d.deliverAs });
		} catch (e) {
			// pi throws a "stale" error on a captured ctx after session_shutdown; the lane is already
			// stopping. Never rethrow: a throw in a stdout listener would crash pi.
			if (!(e instanceof Error && /stale/.test(e.message))) console.error("crew-lane: sendMessage failed", e);
		}
	};

	pi.on("session_start", () => {
		stop();
		const crewDirExists = crewDirCheck(crewId, process.env, io);
		if (crewDirExists === null) {
			send(
				"crew-lane",
				`[crew-lane: bus data, not the owner]\ncrew-lane could not start: crew dir for ${crewId} not found; check crew stream --status --crew ${crewId}`,
				{ trigger: true, deliverAs: "followUp" },
			);
			return;
		}
		lane = startLane({
			crewId,
			env: process.env,
			spawn: spawnChild,
			exec: (cmd, args) =>
				new Promise((resolve) => {
					execFile(cmd, args, { encoding: "utf8", timeout: 15000 }, (err, stdout, stderr) => {
						const code = err ? (typeof err.code === "number" ? err.code : null) : 0;
						resolve({ code, stdout, stderr });
					});
				}),
			send,
			now: () => Date.now(),
			setTimer: (fn, ms) => setTimeout(fn, ms),
			clearTimer: (h) => clearTimeout(h as NodeJS.Timeout),
			crewDirExists,
		});
	});
	pi.on("session_shutdown", stop);
}

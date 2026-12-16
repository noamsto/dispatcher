{
  description = "dispatcher — shell-based agent-orchestration harness";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    # Separate pin: `claude plugin test` landed after the main nixpkgs lock's
    # claude-code (2.1.220). Only the mod-tests runner reads it.
    nixpkgs-claude.url = "github:NixOS/nixpkgs/7a0f122f5090cf4c2ade2a13a0e229d4e19ba71f";
    # Separate pin: the main lock's pi-coding-agent trails contract.txt's pinned
    # version. Only the pi-subagent-typecheck check reads it; bump with the pin.
    nixpkgs-pi.url = "github:NixOS/nixpkgs/d7b359e883fdb05ec71daf77bb6b411607564dfd";
    flake-parts.url = "github:hercules-ci/flake-parts";
    treefmt-nix = {
      url = "github:numtide/treefmt-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    git-hooks-nix = {
      url = "github:cachix/git-hooks.nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs = inputs @ {flake-parts, ...}:
    flake-parts.lib.mkFlake {inherit inputs;} {
      systems = ["x86_64-linux" "aarch64-linux" "aarch64-darwin"];

      imports = [
        inputs.treefmt-nix.flakeModule
        inputs.git-hooks-nix.flakeModule
      ];

      # Consumed as `inputs.dispatcher.homeManagerModules.default`. Takes `self`
      # so it can reach the adapter trees and the per-system packages.
      flake.homeManagerModules.default = import ./nix/hm-module.nix inputs.self;

      perSystem = {
        pkgs,
        config,
        system,
        ...
      }: let
        # `claude plugin test` is the only runner for the mod's
        # `claude-code/testing` kit (it ships inside the binary), and the
        # binary is unfree. Allow just that one package; the wrapped `claude`
        # on a dev machine rejects `plugin test`, so the pin is the way in.
        claudeCode =
          (import inputs.nixpkgs-claude {
            inherit system;
            config.allowUnfreePredicate = p: pkgs.lib.getName p == "claude-code";
          }).claude-code;
        # Runs the mod tests hermetically: HOME is a scratch dir (no login, no
        # config) and the function-hooks gate the test runner needs is set.
        modTests = pkgs.writeShellApplication {
          name = "mod-tests";
          runtimeInputs = [pkgs.git];
          text = ''
            home=$(mktemp -d)
            trap 'rm -rf "$home"' EXIT
            export HOME=$home CLAUDE_CODE_ENABLE_FUNCTION_HOOKS=1
            ${claudeCode}/bin/claude plugin test "''${1:-$(git rev-parse --show-toplevel)/adapters/claude-code/plugin}"
          '';
        };
        # The package set with `lockedSettings` (a JSON file, or null for none)
        # baked into dispatch-config as its locked layer. nix/hm-module.nix
        # calls it with the file it generates.
        mkPackages = lockedSettings: mkPackagesWith lockedSettings ./adapters/core/skills;
        # `skills` is the dir baked as @skillsDir@; nix/hm-module.nix passes a
        # derived one when it adds a skill, so the exported
        # DISPATCHER_SKILLS_DIR equals the baked default (else _resolve_dir
        # treats it as stale).
        mkPackagesWith = lockedSettings: skills: let
          protocols = ./adapters/core/protocols;
          # @protocolDir@ is the build-time default for the env-overridable
          # PROTOCOL_DIR in dispatch.sh / dispatcher.sh. Substituting a store
          # path here is what frees them from the old ~/nix-config literal.
          # @protocolRev@ (#184, #193) is a content hash of the same directory
          # baked into dispatch.sh / dispatch-resume.sh; their runtime guard
          # recomputes that hash from the files actually in $PROTOCOL_DIR and
          # refuses a mismatch, so a checkout override that drifted from this
          # build cannot launch workers against an old protocol contract. A
          # stale store-path DISPATCHER_PROTOCOL_DIR export (a long-lived shell
          # after a rebuild) never reaches that check: _resolve_dir ignores it
          # with a notice and uses @protocolDir@ (#303). There is
          # no committed PROTOCOL_REV file to read or regenerate — the guard is
          # definitionally fresh, which is what lets two PRs editing different
          # protocol files merge in either order without conflict. readDir/
          # attrNames sort byte-wise and hashFile reads the store copy, so this
          # is reproducible, pure, and free of timestamps or git calls; the
          # runtime bash copy of the rule lives in _check_protocol_rev and is
          # pinned to this one by tests/module.bats.
          protocolFiles = builtins.attrNames (builtins.readDir protocols);
          protocolRev = builtins.substring 0 16 (builtins.hashString "sha256"
            (builtins.concatStringsSep "" (map
              (n: "${n}:${builtins.hashFile "sha256" (protocols + "/${n}")};")
              protocolFiles)));
          # @skillsDir@ (the `skills` argument) is the build-time default for
          # the env-overridable DISPATCHER_SKILLS_DIR that pi workers are
          # handed via --skill. By default the source tree itself, not a
          # projection: gen-adapters.sh copies the same directory into the
          # other three adapter trees.
          # The crew entrypoint's code: every subcommand, plus the help routing
          # and the `*)` fallback crew.sh used to own (#821). The `crew` package
          # below installs this binary as `crew`; `crew-go` is the same file under
          # its own name, which worktree-git.sh bakes as @crewGoBin@ and the test
          # suite builds for itself. It references nothing in the flake, so crew
          # listing it closes no eval-time cycle. git and tmux come from crew's own
          # PATH at run time, and git is a check input because the bus tests run
          # real `git init`/`git worktree`. buildGoModule names the binary after the
          # module path's last element ("crew"), so postInstall renames it.
          crewGo = pkgs.buildGoModule {
            # `name`, not just pname/version, for the same reason as crew-dash.
            name = "crew-go";
            pname = "crew-go";
            version = "0.1.0";
            # buswatch is a sibling module crew replaces to ../buswatch, so the
            # source root holds both. Its vendored source is part of this hash:
            # any buswatch edit needs the crew-go, crew-dash and buswatch-tests
            # vendorHashes refreshed.
            src = pkgs.lib.fileset.toSource {
              root = ./.;
              fileset = pkgs.lib.fileset.unions [./crew ./buswatch];
            };
            modRoot = "crew";
            vendorHash = "sha256-qxWFRJSnB8oD/R51T+ooJQyr2vf4oPauIVhTf+1+u4Q=";
            # stall-watch sources the two libs dispatch.sh shares, under the
            # pinned bash (the interpreter writeShellApplication gives crew);
            # `crew class` and the rate sweep run model-resolve under it too; the
            # supervisor's pi gate and the two guards it runs are baked the same way.
            ldflags = ["-s" "-w" "-X main.bashBin=${pkgs.bash}/bin/bash" "-X main.flockBin=${pkgs.flock}/bin/flock" "-X main.budgetGateLib=${./adapters/core/budget-gate.sh}" "-X main.publicLeakGuard=${./adapters/core/public-leak-guard.sh}" "-X main.localModelsLib=${./adapters/core/local-models.sh}" "-X main.modelResolveScript=${./adapters/core/model-resolve.sh}" "-X main.supGatePath=${./adapters/pi/extensions/sup-gate/index.ts}" "-X main.supGateSHA256=${builtins.hashFile "sha256" ./adapters/pi/extensions/sup-gate/index.ts}" "-X main.secretReadGuard=${./adapters/core/secret-read-guard.sh}" "-X main.tmuxServerGuard=${./adapters/core/tmux-server-guard.sh}"];
            nativeCheckInputs = [pkgs.git pkgs.ps];
            postInstall = "mv $out/bin/crew $out/bin/crew-go";
          };

          # The git-config guard runs in crew-go, so every consumer of the
          # worktree-git lib needs the binary; the lib carries it as @crewGoBin@.
          worktreeGitLib =
            pkgs.writeText "worktree-git.sh"
            (builtins.replaceStrings ["@crewGoBin@"] ["${crewGo}/bin/crew-go"]
              (builtins.readFile ./adapters/core/worktree-git.sh));
          sub =
            builtins.replaceStrings
            ["@protocolDir@" "@protocolRev@" "@skillsDir@" "@reviewersDir@" "@criticsDir@" "@crossRepoHintLib@" "@publicLeakGuard@" "@worktreeGitLib@" "@grantCheckLib@" "@claudeWorkerSettingsLib@" "@localModelsLib@" "@budgetGateLib@" "@openrouterKeyLib@" "@laneProfilesDir@" "@agentBrowserWorkerConfig@" "@piDir@" "@modelResolve@" "@launcherCommonLib@"]
            ["${protocols}" "${protocolRev}" "${skills}" "${./adapters/core/reviewers}" "${./adapters/core/critics}" "${./adapters/core/cross-repo-hint.sh}" "${./adapters/core/public-leak-guard.sh}" "${worktreeGitLib}" "${./adapters/core/grant-check.sh}" "${./adapters/core/claude-worker-settings.sh}" "${./adapters/core/local-models.sh}" "${./adapters/core/budget-gate.sh}" "${./adapters/core/openrouter-key.sh}" "${./adapters/core/lane-profiles}" "${./adapters/core/agent-browser-worker.json}" "${./adapters/pi}" "${./adapters/core/model-resolve.sh}" "${./adapters/core/launcher-common.sh}"];
          # The settings resolver (#560), with defaults.json baked in as its base
          # layer. withConfig bakes its path into the consumers as the default for
          # their env-overridable DISPATCH_CONFIG_BIN, the WORKTREE_GIT_LIB idiom.
          dispatchConfig = pkgs.writeShellApplication {
            name = "dispatch-config";
            runtimeInputs = with pkgs; [jq coreutils];
            text =
              builtins.replaceStrings
              (["@defaultsJson@"] ++ pkgs.lib.optional (lockedSettings != null) "@lockedSettings@")
              (["${./adapters/core/defaults.json}"] ++ pkgs.lib.optional (lockedSettings != null) "${lockedSettings}")
              (builtins.readFile ./adapters/core/dispatch-config.sh);
          };
          withConfig = builtins.replaceStrings ["@dispatchConfig@"] ["${dispatchConfig}/bin/dispatch-config"];
          # @launcherRuntimePath@ (#936) is a launcher's own pinned tool PATH:
          # exactly the dirs writeShellApplication's preamble prepends, i.e.
          # `lib.makeBinPath` of the very list passed as its runtimeInputs, so the
          # dirs a launcher strips cannot drift from the dirs it was given. Its
          # script removes them from PATH for the engine it launches; a raw run
          # from a checkout never gets the substitution and leaves PATH alone.
          launcherPath = runtimeInputs:
            builtins.replaceStrings ["@launcherRuntimePath@"] [(pkgs.lib.makeBinPath runtimeInputs)];
          # gh trails PATH instead of leading it: the pinned gh ignores the
          # oauth_token entry newer gh writes to hosts.yml, so a leading one would
          # shadow the profile's gh. Trailing, the profile's gh wins and this one
          # still resolves when the profile has none.
          ghFallback = "export PATH=\"$PATH:${pkgs.lib.makeBinPath [pkgs.gh]}\"\n";
        in rec {
          dispatch-config = dispatchConfig;
          crew-go = crewGo;

          # Its own binary, not a crew subcommand: the primitive is standalone by
          # design (no crew, no bus, no dispatcher) and `crew pr-watch` only
          # wraps it to post the event.
          pr-watch = pkgs.writeShellApplication {
            name = "pr-watch";
            runtimeInputs = with pkgs; [git jq gnused gnugrep coreutils];
            text = ghFallback + builtins.readFile ./adapters/core/pr-watch.sh;
          };

          # The `crew` command: the Go binary behind a PATH wrapper. The tools the
          # writeShellApplication preamble used to prepend for crew.sh are prefixed
          # here instead, so every subcommand still finds its helper:
          #   gtrash for `reap` (trashing a finished worker's task doc; gh, for PR
          #   state, is suffixed so the profile's gh wins); crew-dash for `dash`;
          #   dispatch-config (#606) so `crew rate` resolves the burn table with no
          #   DISPATCH_CONFIG_BIN; refresh-budget so stall-watch's budget: detector reads a fresh cache; pr-watch for
          #   `crew pr-watch`, which shells out to it.
          #
          # --inherit-argv0 is not cosmetic: the wrapper must hand the binary its
          # own path as argv[0], because that is what CREW_SELF is derived from and
          # CREW_SELF must name the entry a home-manager switch repoints —
          # roster-render compares it against the installed `crew` and re-execs on a
          # switch (crew/internal/entry/self.go). Without it the binary would report
          # the store path makeWrapper execs, which is a build, not the entry.
          #
          # crew never references the protocols and sources no shared lib: the two
          # libs stall-watch needs and the public-leak guard script are baked into
          # crewGo's ldflags.
          crew = let
            # gnused, findutils, curl, betterleaks: the public-leak guard
            # `crew retro --sweep` runs on issue text; betterleaks is what scans for
            # secrets, so dropping it silently weakens the guard. gawk, jq: the secret-read
            # and tmux-server guards `crew sup run` runs; a missing one makes every
            # guarded call deny. `crew sup run` also runs the public-leak guard on bash
            # calls and denies on its "secret scan skipped" notice, so betterleaks is
            # needed there too.
            runtimeInputs = (with pkgs; [git jq coreutils gnugrep tmux gtrash procps resvg gnused findutils curl betterleaks gawk]) ++ [pr-watch dispatch-config crew-dash refresh-budget];
          in
            pkgs.runCommand "crew" {nativeBuildInputs = [pkgs.makeWrapper];} ''
              mkdir -p $out/bin
              makeWrapper ${crewGo}/bin/crew-go $out/bin/crew \
                --inherit-argv0 \
                --prefix PATH : ${pkgs.lib.makeBinPath runtimeInputs} \
                --suffix PATH : ${pkgs.lib.makeBinPath [pkgs.gh]} \
                --set-default AEYE_D2_FONT_DIR ${pkgs.source-sans}/share/fonts/truetype
            '';

          # crew is deliberately NOT a runtime input of crew-dash: crew lists
          # crew-dash so its `dash` subcommand can exec this one, and naming
          # crew here would close that into an eval-time cycle (the
          # dispatch-resume precedent above). `crew dash` resolves `crew` from
          # CREW_BIN, its own readlink'd path, instead. buildGoModule names the
          # binary after the module path's last element ("dash"), so
          # postInstall renames it before wrapping.
          crew-dash = pkgs.buildGoModule {
            # `name`, not just pname/version: the hm module installs it into
            # home.packages, and tests/module.bats checks p.name literally —
            # buildGoModule would otherwise default it to "crew-dash-0.1.0".
            name = "crew-dash";
            pname = "crew-dash";
            version = "0.1.0";
            src = pkgs.lib.fileset.toSource {
              root = ./.;
              fileset = pkgs.lib.fileset.unions [./dash ./buswatch];
            };
            modRoot = "dash";
            vendorHash = "sha256-shXU7nFSzvwew1EogB1+dpFG6clnWx5SjvKQfPRJVNs=";
            ldflags = ["-s" "-w" "-X main.dispatchConfigBin=${dispatchConfig}/bin/dispatch-config"];
            nativeBuildInputs = [pkgs.makeWrapper];
            # The copy-paste quoting test round-trips through fish and fails
            # without it.
            nativeCheckInputs = [pkgs.fish];
            postInstall = ''
              mv $out/bin/dash $out/bin/crew-dash
              wrapProgram $out/bin/crew-dash --prefix PATH : ${pkgs.lib.makeBinPath [refresh-budget pkgs.git]}
            '';
          };

          dispatch = let
            # One list, read twice: the preamble's runtimeInputs and the bake.
            # direnv: pre-allows the freshly scaffolded worktree's .envrc (#40).
            # curl, gnugrep, betterleaks: the public-leak guard a mint runs its
            # issue body through.
            # lead-launcher: resolved by `command -v` into the lead's launch line as
            # a store path; the HM module doesn't install it, so it stays here (#700).
            rt = (with pkgs; [git jq gnused coreutils findutils diffutils tmux direnv curl gnugrep betterleaks procps gnutar]) ++ [crew dispatch-resume dispatch-migrate lead-launcher];
          in
            pkgs.writeShellApplication {
              name = "dispatch";
              runtimeInputs = rt;
              text = ghFallback + launcherPath rt (withConfig (sub (builtins.readFile ./adapters/core/dispatch.sh)));
            };

          # `dispatch` is deliberately NOT in runtimeInputs: the dispatch
          # package above lists dispatch-resume so its `resume` subcommand can
          # exec this one, and naming dispatch here would close that into an
          # eval-time cycle. dispatch-resume resolves `dispatch` from the
          # ambient PATH instead — the same ambient-tool pattern dispatch
          # itself uses for `wt`.
          dispatch-resume = let
            # One list, read twice: the preamble's runtimeInputs and the bake.
            rt = (with pkgs; [git jq gnused gnugrep coreutils findutils diffutils tmux procps flock]) ++ [crew];
          in
            pkgs.writeShellApplication {
              name = "dispatch-resume";
              runtimeInputs = rt;
              text = ghFallback + launcherPath rt (withConfig (sub (builtins.readFile ./adapters/core/dispatch-resume.sh)));
            };

          dispatcher-setup = pkgs.writeShellApplication {
            name = "dispatcher-setup";
            runtimeInputs = with pkgs; [jq coreutils diffutils openssh gnugrep gawk];
            text = withConfig (sub (builtins.readFile ./adapters/core/dispatcher-setup.sh));
          };

          # Reached only as `dispatch migrate`, so it ships inside dispatch's
          # runtimeInputs and nowhere else. It resolves `dispatch` (the remote
          # resume) from the ambient PATH, as dispatch-resume does.
          dispatch-migrate = pkgs.writeShellApplication {
            name = "dispatch-migrate";
            runtimeInputs = (with pkgs; [git jq gnused gnugrep coreutils gzip tmux]) ++ [crew];
            text = sub (builtins.readFile ./adapters/core/dispatch-migrate.sh);
          };

          dispatcher = let
            rt = (with pkgs; [git jq coreutils diffutils tmux]) ++ [crew];
          in
            pkgs.writeShellApplication {
              name = "dispatcher";
              runtimeInputs = rt;
              text =
                builtins.replaceStrings ["@dispatcherSetup@"] ["${dispatcher-setup}/bin/dispatcher-setup"]
                (launcherPath rt (withConfig (sub (builtins.readFile ./adapters/core/dispatcher.sh))));
            };

          lead-launcher = let
            rt = (with pkgs; [coreutils jq procps findutils]) ++ [crew];
          in
            pkgs.writeShellApplication {
              name = "lead-launcher";
              runtimeInputs = rt;
              text = launcherPath rt (sub (builtins.readFile ./adapters/core/lead-launcher.sh));
            };

          overseer = let
            rt = (with pkgs; [git jq coreutils]) ++ [dispatch-config dispatcher];
          in
            pkgs.writeShellApplication {
              name = "overseer";
              runtimeInputs = rt;
              text = withConfig (builtins.readFile ./adapters/core/overseer.sh);
            };

          refresh-scores = pkgs.writeShellApplication {
            name = "refresh-scores";
            runtimeInputs = with pkgs; [curl jq coreutils];
            text = sub (builtins.readFile ./adapters/core/refresh-scores.sh);
          };

          refresh-budget = pkgs.writeShellApplication {
            name = "refresh-budget";
            runtimeInputs = with pkgs; [curl jq coreutils tmux findutils gnugrep];
            text = withConfig (sub (builtins.readFile ./adapters/core/refresh-budget.sh));
          };

          refresh-models = pkgs.writeShellApplication {
            name = "refresh-models";
            runtimeInputs = with pkgs; [jq gnugrep gnused coreutils curl];
            text = builtins.readFile ./adapters/core/refresh-models.sh;
          };

          refresh-harness = pkgs.writeShellApplication {
            name = "refresh-harness";
            runtimeInputs = (with pkgs; [coreutils curl findutils gawk gnugrep gnused jq binutils]) ++ [crew dispatch];
            text = ghFallback + builtins.replaceStrings ["@harnessTree@"] ["${inputs.self}"] (builtins.readFile ./adapters/core/refresh-harness.sh);
          };

          # yq-go is a runtime input, not just a devShell one: the resolver
          # parses the harness reviewers' frontmatter with it and its preflight
          # rejects any other yq, so it must not depend on whatever yq happens
          # to be ambient on a caller's PATH.
          reviewer-roster = pkgs.writeShellApplication {
            name = "reviewer-roster";
            runtimeInputs = with pkgs; [git jq yq-go coreutils gawk diffutils];
            text = builtins.replaceStrings ["@reviewersDir@"] ["${./adapters/core/reviewers}"] (builtins.readFile ./adapters/core/reviewers/resolve-roster.sh);
          };

          permission-check = pkgs.writeShellApplication {
            name = "permission-check";
            # crew: a --host worker's check routes through `crew remote-run`; with
            # crew missing the route lookup would fail and the check run locally.
            runtimeInputs = (with pkgs; [jq coreutils findutils gnused tmux git procps]) ++ [crew];
            text = withConfig (sub (builtins.readFile ./adapters/core/permission-check.sh));
          };

          completions = pkgs.runCommand "completions" {} ''
            dir=$out/share/fish/vendor_completions.d
            mkdir -p "$dir"
            ${crewGo}/bin/crew-go completion fish >"$dir/crew.fish"
            cp ${./completions}/*.fish "$dir/"
          '';

          default = pkgs.symlinkJoin {
            name = "dispatcher-all";
            paths = [crew crew-dash dispatch dispatch-resume dispatch-config dispatcher dispatcher-setup lead-launcher overseer refresh-scores refresh-budget refresh-models refresh-harness pr-watch reviewer-roster permission-check completions];
          };
        };
      in {
        treefmt = {
          projectRootFile = "flake.nix";
          # Vendored shell is payload, not our source: it must stay
          # byte-identical to upstream so this extraction can prove it changed
          # no behaviour. They happen to be shfmt-clean today, so nothing is
          # rewritten right now — the exclude is what keeps a future upstream
          # edit from being silently reformatted on its way in.
          # dispatcher.sh is NOT excluded: that one is ours, ported from fish.
          # dispatch-notify.sh is excluded too: it carries the _bus_append and
          # _is_engine_cmd copies tests/adapters.bats byte-compares against the
          # shared libs, so a formatter pass must not touch one copy without
          # the other.
          settings.global.excludes = [
            "adapters/core/dispatch-notify.sh"
            "adapters/claude-code/plugin/scripts/*"
            "adapters/codex/plugin/scripts/*"
          ];
          programs = {
            alejandra.enable = true;
            shfmt = {
              enable = true;
              indent_size = 2;
            };
            gofmt.enable = true;
          };
        };

        pre-commit.settings.package = pkgs.prek;

        pre-commit.settings.hooks = {
          statix.enable = true;
          deadnix.enable = true;
          alejandra.enable = true;
          shellcheck = {
            enable = true;
            # .envrc: sourced by direnv, no shebang (SC2148).
            # .bats: a test DSL, not plain bash — shellcheck misparses `done`
            # as a loop keyword (SC1010), the `VAR= cmd` idiom (SC1007), and
            # bats-invoked helpers as dead (SC2329). CI lints core shell
            # explicitly via `shellcheck adapters/core/*.sh`, not the tests.
            excludes = ["^\\.envrc$" "\\.bats$"];
          };
          prettier = {
            enable = true;
            # .bats: prettier has no bats formatter and mangles the DSL.
            #
            # ^adapters/: all vendored payload or generator output, never
            # hand-authored here. Reformatting it broke two things — it rewrote
            # nested code fences inside a teammate prompt template (these files
            # are instructions a model reads, so their bytes are content), and
            # it would deadlock CI's drift gate, which regenerates the adapters
            # and asserts no diff.
            #
            # ^dash/.*/testdata/: golden ui View() frames are width-padded on
            # purpose and carry trailing spaces as part of the fixture.
            # ^crew/.*/testdata/: byte-exact jq output goldens (concatenated
            # JSON values, escapes, trailing blank lines) that jq produced.
            excludes = ["\\.bats$" "^adapters/" "^dash/.*/testdata/" "^crew/.*/testdata/"];
          };
          check-merge-conflicts.enable = true;
          trim-trailing-whitespace = {
            enable = true;
            # Same goldens reason as prettier's exclude above.
            excludes = ["^dash/.*/testdata/" "^crew/.*/testdata/"];
          };
        };

        checks = {
          # Fails `nix flake check` on doc drift even without a full checkout run
          # of gen-adapters.sh (#560) — mirrors the tier-map conformance test's
          # role for dispatch.sh, but for the generated doc regions.
          model-map-doc = pkgs.runCommand "model-map-doc" {nativeBuildInputs = with pkgs; [bash jq gawk diffutils coreutils gnused];} "bash ${./scripts/gen-model-map-doc.sh} --check ${./adapters/core/defaults.json} ${./adapters/core/protocols/dispatch-orchestration.md} && touch $out";

          # The pi subagent extension's child-spawn contract: fails when our pinned
          # copy drifts from the argv/event/agent-dir lines the dispatcher relies on.
          pi-subagent-contract = pkgs.runCommand "pi-subagent-contract" {nativeBuildInputs = with pkgs; [bash coreutils gnugrep gnused gawk];} "bash ${./scripts/pi-subagent-contract.sh} --pinned ${./adapters/pi/extensions/subagent} --contract ${./adapters/pi/extensions/subagent/contract.txt} && touch $out";

          # tsc over the same extension against the types of the pi pinned in
          # contract.txt: an import or API a pi upgrade drops fails here, not at
          # runtime in a worker.
          pi-subagent-typecheck = import ./nix/pi-subagent-typecheck.nix {
            inherit pkgs;
            pi = inputs.nixpkgs-pi.legacyPackages.${system}.pi-coding-agent;
            contract = ./adapters/pi/extensions/subagent/contract.txt;
            src = ./adapters/pi/extensions/subagent;
          };

          # The child-exit logic of the same extension (outcome.ts), run offline by
          # node's test runner against real child processes: the SIGTERM→SIGKILL
          # escalation and a signal exit being a failed result. The contract check
          # byte-checks the spawn lines and the typecheck only runs tsc, so nothing
          # else ever executes that code.
          # Runs the .ts test file as-is, so it needs node with unflagged type
          # stripping and --test-force-exit (node ≥ 22.18 / 23.6); the assert names
          # that requirement if a nixpkgs bump ever drops it.
          pi-subagent-behaviour = assert pkgs.lib.versionAtLeast pkgs.nodejs.version "22.18";
            pkgs.runCommand "pi-subagent-behaviour" {
              nativeBuildInputs = [pkgs.nodejs pkgs.gnugrep];
            } ''
              work=$(mktemp -d)
              # Every .ts in the dir, so a test added next to outcome.test.ts is run
              # rather than silently skipped — same reason as the typecheck's cp glob.
              cp ${./adapters/pi/extensions/subagent}/*.ts "$work/"
              # lane.test.ts classifies every roster agent by file name
              cp -r ${./adapters/pi/agents} "$work/agents"
              printf '{"type":"module"}\n' >"$work/package.json"
              cd "$work"
              # --test-force-exit: a leaked child holds its stdio pipe open, which would
              # otherwise keep node alive until the timeout even though every test
              # awaited its own child's close.
              # The tap reporter is pinned so the guard below has one format to read,
              # and pipefail so a red run cannot hide behind tee.
              set -o pipefail
              timeout 300 node --test --test-force-exit --test-reporter=tap | tee test.log
              # Discovery is by filename, and node exits 0 when it matches nothing: a
              # renamed test would leave this check green with zero tests run.
              grep -Eq '^# pass [1-9]' test.log
              touch $out
            '';

          # The supervisor's pi gate extension, typechecked like the subagent one.
          sup-gate-typecheck = import ./nix/pi-subagent-typecheck.nix {
            inherit pkgs;
            name = "sup-gate-typecheck";
            pi = inputs.nixpkgs-pi.legacyPackages.${system}.pi-coding-agent;
            contract = ./adapters/pi/extensions/subagent/contract.txt;
            src = ./adapters/pi/extensions/sup-gate;
          };

          # The gate's tests import typebox at runtime, so node_modules is pi's,
          # symlinked rather than copied.
          sup-gate-behaviour = let
            pi = inputs.nixpkgs-pi.legacyPackages.${system}.pi-coding-agent;
            root = "${pi}/lib/node_modules/pi-monorepo";
          in
            assert pkgs.lib.versionAtLeast pkgs.nodejs.version "22.18";
              pkgs.runCommand "sup-gate-behaviour" {
                nativeBuildInputs = [pkgs.nodejs pkgs.gnugrep];
              } ''
                work=$(mktemp -d)
                ln -s ${root}/node_modules "$work/node_modules"
                cp ${./adapters/pi/extensions/sup-gate}/*.ts "$work/"
                printf '{"type":"module"}\n' >"$work/package.json"
                cd "$work"
                set -o pipefail
                timeout 300 node --test --test-force-exit --test-reporter=tap | tee test.log
                grep -Eq '^# pass [1-9]' test.log
                touch $out
              '';

          # The pi dispatcher's crew-lane extension: index.ts is typechecked against
          # pi's types; lane.ts and its tests import nothing external.
          crew-lane-typecheck = import ./nix/pi-subagent-typecheck.nix {
            inherit pkgs;
            name = "crew-lane-typecheck";
            pi = inputs.nixpkgs-pi.legacyPackages.${system}.pi-coding-agent;
            contract = ./adapters/pi/extensions/subagent/contract.txt;
            src = ./adapters/pi/extensions/crew-lane;
          };

          crew-lane-behaviour = assert pkgs.lib.versionAtLeast pkgs.nodejs.version "22.18";
            pkgs.runCommand "crew-lane-behaviour" {
              nativeBuildInputs = [pkgs.nodejs pkgs.gnugrep];
            } ''
              work=$(mktemp -d)
              cp ${./adapters/pi/extensions/crew-lane}/*.ts "$work/"
              printf '{"type":"module"}\n' >"$work/package.json"
              cd "$work"
              set -o pipefail
              timeout 300 node --test --test-force-exit --test-reporter=tap | tee test.log
              grep -Eq '^# pass [1-9]' test.log
              touch $out
            '';

          # The values crewGo bakes via ldflags must survive into the binary.
          sup-gate-baked = pkgs.runCommand "sup-gate-baked" {nativeBuildInputs = [pkgs.gnugrep];} ''
            for v in \
              ${./adapters/pi/extensions/sup-gate/index.ts} \
              ${builtins.hashFile "sha256" ./adapters/pi/extensions/sup-gate/index.ts} \
              ${./adapters/core/secret-read-guard.sh} \
              ${./adapters/core/tmux-server-guard.sh} \
              ${pkgs.flock}/bin/flock; do
              grep -qF -- "$v" ${config.packages.crew-go}/bin/crew-go || { echo "crew-go does not embed $v" >&2; exit 1; }
            done
            touch $out
          '';

          # `nix flake check` only evaluates packages, not builds them — these
          # make it build, which runs buildGoModule's `go test ./...` (doCheck).
          inherit (config.packages) crew-dash crew-go;

          # buswatch is vendored into crew-go and crew-dash, whose tests do not
          # run its own suite.
          buswatch-tests = pkgs.buildGoModule {
            name = "buswatch-tests";
            pname = "buswatch-tests";
            version = "0.1.0";
            src = ./buswatch;
            vendorHash = "sha256-Gt+D69n3xUiZDkV6yClL3mJFIAELl9JWPF49JYTdLH0=";
            installPhase = "touch $out";
          };

          # Runs adapters/claude-code/plugin/hooks/*.test.ts, which nothing else
          # in CI executes.
          mod-tests = pkgs.runCommand "mod-tests" {} ''
            ${modTests}/bin/mod-tests ${./adapters/claude-code/plugin}
            touch $out
          '';

          # Validates the plugin tree the Home Manager module ships with the
          # agent-browser skill joined in, built by the module's own helper: a
          # symlinked component fails validation and its agents never load.
          claude-plugin-joined = pkgs.runCommand "claude-plugin-joined" {} ''
            export HOME=$TMPDIR
            ${claudeCode}/bin/claude plugin validate ${import ./nix/join-skill.nix {inherit pkgs;} "claude-skills-agent-browser" ./adapters/claude-code/plugin "skills" ./nix/agent-browser-skill}
            touch $out
          '';
        };

        packages = mkPackages null;

        legacyPackages = {inherit mkPackages mkPackagesWith;};

        devShells.default = pkgs.mkShell {
          inherit (config.pre-commit) shellHook;
          AEYE_D2_FONT_DIR = "${pkgs.source-sans}/share/fonts/truetype";
          packages =
            config.pre-commit.settings.enabledPackages
            ++ [
              config.treefmt.build.wrapper
              pkgs.bats
              pkgs.parallel
              pkgs.shellcheck
              # fish: tests/completions.bats runs `fish -n` and `complete -C`
              # over the shipped completion files.
              pkgs.fish
              pkgs.jq
              # check-jsonschema: tests/refresh-budget.bats validates the
              # engine-budget.json cache against docs/engine-budget.schema.json.
              pkgs.check-jsonschema
              # yq-go: tests/adapters.bats parses generated codex skill
              # frontmatter to prove it is valid YAML. Without it here the test
              # silently uses whatever yq leaks in from the user profile and
              # fails in CI.
              pkgs.yq-go
              # resvg, source-sans: the rosterrender resvg tests rasterize the
              # roster board under aeye's font setup (AEYE_D2_FONT_DIR) and skip
              # when either is missing.
              pkgs.resvg
              pkgs.source-sans
              # d2: validate and render the plan's .d2 diagrams (`d2 --theme 0|200`).
              # Not in the dispatch launcher list: launcherPath strips those dirs
              # from the engine's PATH, so d2 would never reach a worker there.
              pkgs.d2
              pkgs.git
              pkgs.tmux
              pkgs.flock
              pkgs.gh
              pkgs.go
              pkgs.golangci-lint
              # mod-tests: runs the claude plugin mod tests the way the
              # `mod-tests` flake check does.
              modTests
              # mawk, nawk, and (on Linux) BusyBox awk: tests/secret-read-guard.bats
              # runs the credential-read rule under each awk implementation.
              # BusyBox is wrapped as busybox-awk because busybox on PATH would
              # shadow coreutils.
              pkgs.mawk
              pkgs.nawk
            ]
            ++ pkgs.lib.optionals pkgs.stdenv.isLinux [(pkgs.writeShellScriptBin "busybox-awk" ''exec ${pkgs.busybox}/bin/busybox awk "$@"'')];
        };
      };
    };
}

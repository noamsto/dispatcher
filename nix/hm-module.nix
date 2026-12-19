self: {
  config,
  lib,
  pkgs,
  ...
}: let
  cfg = config.programs.dispatcher;
  ccPlugin = "${self}/adapters/claude-code/plugin";
  codexPlugin = "${self}/adapters/codex/plugin";
  codexVersion = (lib.importJSON "${codexPlugin}/.codex-plugin/plugin.json").version;
  codexCache = ".codex/plugins/cache/dispatcher/dispatcher";
  agyPlugin = "${self}/adapters/agy/plugin";
  hasEngine = e: let
    names =
      if e == "cursor" || e == "grok"
      then ["cursor" "grok"]
      else [e];
  in
    cfg.engines == null || lib.any (n: lib.elem n cfg.engines) names;
  # `github` or `linear:TEAM`. TEAM is `[A-Z][A-Z0-9]*`.
  trackerValue = lib.types.strMatching "github|linear:[A-Z][A-Z0-9]*";

  # The locked settings layer baked into dispatch-config: always
  # profile+grantRoots, the rest only when set here, so an unset option leaves
  # the key to the out-of-store user settings file or the base default.
  openrouterLocked = lib.filterAttrs (_: v: v != null) {
    inherit (cfg.openrouter) keyFile;
    monthlyUsd = cfg.openrouter.monthlyTarget;
  };
  anthropicLocked = lib.filterAttrs (_: v: v != null) {
    inherit (cfg.anthropic) adminKeyFile;
  };
  overseerLocked = lib.filterAttrs (_: v: v != null) {
    inherit (cfg.overseer) autoRelaunch autoStart acceptTrust digestEvery root;
  };
  # Nix has no \u escape; the C1 controls (U+0080-U+009F) are built from JSON.
  c1 = map (n: builtins.fromJSON "\"\\u${lib.fixedWidthString 4 "0" (lib.toHexString n)}\"") (lib.range 128 159);
  superAgentLocked = lib.filterAttrs (_: v: v != null) {
    inherit (cfg.superAgent) remoteControl homeHost sessionName root mcp;
  };
  cleanupLocked = lib.filterAttrs (_: v: v != null) {
    inherit (cfg.cleanup) auto;
  };
  policyLocked = lib.optionalAttrs (cfg.policy.defaults != null) {inherit (cfg.policy) defaults;};
  cleanupAuto = cfg.cleanup.auto != false;
  lockedSettings =
    {inherit (cfg) profile grantRoots;}
    // lib.optionalAttrs (cfg.engines != null) {inherit (cfg) engines;}
    // lib.optionalAttrs (cfg.fleetBudget != null) {inherit (cfg) fleetBudget;}
    // lib.optionalAttrs (cfg.fleetBackfillAfter != null) {inherit (cfg) fleetBackfillAfter;}
    // lib.optionalAttrs (cfg.fleetHeadTimeout != null) {inherit (cfg) fleetHeadTimeout;}
    // lib.optionalAttrs (cfg.repoTrackers != null) {inherit (cfg) repoTrackers;}
    // lib.optionalAttrs (cfg.orgTrackers != null) {inherit (cfg) orgTrackers;}
    // lib.optionalAttrs (openrouterLocked != {}) {openrouter = openrouterLocked;}
    // lib.optionalAttrs (anthropicLocked != {}) {anthropic = anthropicLocked;}
    // lib.optionalAttrs (cleanupLocked != {}) {cleanup = cleanupLocked;}
    // lib.optionalAttrs (policyLocked != {}) {policy = policyLocked;}
    // lib.optionalAttrs (overseerLocked != {}) {overseer = overseerLocked;}
    // lib.optionalAttrs (superAgentLocked != {}) {superAgent = superAgentLocked;}
    // lib.optionalAttrs (cfg.anthropicCredits != null) {
      anthropicCredits = {
        balance_usd = cfg.anthropicCredits.balanceUsd;
        inherit (cfg.anthropicCredits) expires;
        as_of = cfg.anthropicCredits.asOf;
      };
    }
    // lib.optionalAttrs (cfg.localModels != null) {localModels = lockFields cfg.localModels;}
    // lib.optionalAttrs (cfg.laneProfiles != null) {laneProfiles = lockFields cfg.laneProfiles;}
    // lib.optionalAttrs (cfg.hosts != null) {hosts = lockFields cfg.hosts;}
    // lib.optionalAttrs (cfg.repos != null) {
      repos =
        lib.mapAttrs (_: r: {
          inherit (r) slug;
          push_url = r.pushUrl;
        })
        cfg.repos;
    }
    // lib.optionalAttrs (cfg.workerDeniedMcpServers != null) {inherit (cfg) workerDeniedMcpServers;}
    // lib.optionalAttrs (cfg.chrome != null) {dispatcherChrome = cfg.chrome;}
    // lib.optionalAttrs (cfg.dispatcherMcp != null) {inherit (cfg) dispatcherMcp;}
    // lib.optionalAttrs (cfg.mcpServers != null) {mcpServers = lockFields cfg.mcpServers;};
  # Submodule defaults are emitted into the evalModules result, so an unset
  # `workerNotes`/`notes`/`reasoning` would reach the locked layer as JSON null
  # and dispatch-config would refuse it -- drop the unset fields per entry, the
  # way openrouterLocked drops its unset leaves.
  lockFields = lib.mapAttrs (_: lib.filterAttrs (_: v: v != null));
  localModelKeyValid = k:
    builtins.match "[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._/-]*" k
    != null
    && !(lib.elem (lib.toLower (lib.head (lib.splitString "/" k))) ["openrouter" "anthropic"]);
  badLocalModelKeys =
    lib.optionals (cfg.localModels != null)
    (lib.filter (k: !localModelKeyValid k) (builtins.attrNames cfg.localModels));
  # dispatch-config's iso_epoch: an ISO-8601 date or datetime to epoch seconds,
  # null for a malformed or impossible one (2026-02-30, 2026-13-01). Days come
  # from Howard Hinnant's days_from_civil.
  isoEpoch = s: let
    m = builtins.match "([0-9]{4})-([0-9]{2})-([0-9]{2})(T([0-9]{2}):([0-9]{2})(:([0-9]{2})([.][0-9]+)?)?(Z|([+-])([0-9]{2}):([0-9]{2}))?)?" s;
    n = i: let
      v = builtins.elemAt m i;
    in
      if v == null
      then 0
      else lib.toIntBase10 v;
    y = n 0;
    mo = n 1;
    d = n 2;
    h = n 4;
    mi = n 5;
    sec = n 7;
    oh = n 11;
    om = n 12;
    leap = lib.mod y 4 == 0 && (lib.mod y 100 != 0 || lib.mod y 400 == 0);
    monthDays =
      if mo == 2 && leap
      then 29
      else if mo == 2
      then 28
      else if lib.elem mo [4 6 9 11]
      then 30
      else 31;
    yy =
      if mo <= 2
      then y - 1
      else y;
    marchMonth =
      if mo > 2
      then mo - 3
      else mo + 9;
    era = yy / 400;
    yoe = yy - era * 400;
    doy = (153 * marchMonth + 2) / 5 + d - 1;
    days = era * 146097 + yoe * 365 + yoe / 4 - yoe / 100 + doy - 719468;
    sign =
      if builtins.elemAt m 10 == "-"
      then -1
      else 1;
    off = (oh * 3600 + om * 60) * sign;
  in
    if m == null || mo < 1 || mo > 12 || d < 1 || d > monthDays || h > 23 || mi > 59 || sec > 59 || oh > 23 || om > 59
    then null
    else days * 86400 + h * 3600 + mi * 60 + sec - off;
  # dispatch-config drops an anthropicCredits grant whose dates do not parse
  # or whose asOf is not before expires, so such a grant fails the build.
  badAnthropicCredits = lib.optionals (cfg.anthropicCredits != null) (let
    a = cfg.anthropicCredits;
    e = isoEpoch a.expires;
    s = isoEpoch a.asOf;
  in
    lib.optional (e == null) "expires ${a.expires} is not a real date or datetime"
    ++ lib.optional (s == null) "asOf ${a.asOf} is not a real date or datetime"
    ++ lib.optional (e != null && s != null && s >= e) "asOf ${a.asOf} is not before expires ${a.expires}");
  # dispatch-config's mcpServers name and header rules, so a bad entry fails the
  # build instead of every dispatch.
  badMcpServers =
    lib.optionals (cfg.mcpServers != null)
    (lib.concatMap (n:
      lib.optional (builtins.match "[A-Za-z0-9_-]+" n == null || lib.elem n ["claudeai" "analytics"]) n
      ++ map (h: "${n}.headers.${h}") (lib.filter (h:
        builtins.match "[A-Za-z0-9-]+" h
        == null
        || (builtins.match "([A-Za-z]+ )?[$][{][A-Za-z_][A-Za-z0-9_]*[}]" cfg.mcpServers.${n}.headers.${h}
          == null
          && builtins.match "![^[:space:]][^[:cntrl:]]*" cfg.mcpServers.${n}.headers.${h} == null))
      (builtins.attrNames (lib.optionalAttrs (cfg.mcpServers.${n}.headers != null) cfg.mcpServers.${n}.headers))))
    (builtins.attrNames cfg.mcpServers));
  badHostNames =
    lib.optionals (cfg.hosts != null)
    (lib.filter (h: builtins.match "[A-Za-z0-9][A-Za-z0-9._-]*" h == null) (builtins.attrNames cfg.hosts));
  # dispatch-config's jq [:cntrl:] also matches the C1 controls; Nix's does not.
  # A key that is not normalized never matches git's toplevel, so it is refused.
  badRepoPaths =
    lib.optionals (cfg.repos != null)
    (lib.filter (p:
      builtins.match "/[^[:cntrl:]]*" p
      == null
      || lib.any (c: lib.hasInfix c p) c1
      || lib.hasSuffix "/" p
      || lib.hasInfix "//" p
      || builtins.match ".*/[.][.]?(/.*)?" p != null)
    (builtins.attrNames cfg.repos));
  badHostRepoKeys =
    lib.optionals (cfg.hosts != null)
    (lib.concatMap
      (h: map (r: "${h}.${r}") (lib.filter (r: builtins.match "[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+" r == null) (builtins.attrNames cfg.hosts.${h}.repos)))
      (builtins.attrNames cfg.hosts));
  effortRungs = ["low" "medium" "high" "xhigh" "max"];
  badEffortThinking = lib.optionals (cfg.localModels != null) (lib.concatMap
    (id:
      lib.optionals (cfg.localModels.${id}.effortThinking != null)
      (map (k: "${id}.effortThinking.${k}") (lib.subtractLists effortRungs (builtins.attrNames cfg.localModels.${id}.effortThinking))))
    (builtins.attrNames cfg.localModels));
  # The option type restricts the values to text/image; it cannot express
  # dispatch-config's rule that the list is non-empty, duplicate-free and holds
  # "text", so that half is checked here rather than at dispatch time.
  badLocalModelInputs = lib.optionals (cfg.localModels != null) (lib.concatMap
    (id: let
      v = cfg.localModels.${id}.input;
    in
      lib.optionals
      (v != null && (v == [] || !(lib.elem "text" v) || builtins.length (lib.unique v) != builtins.length v))
      ["${id}.input"])
    (builtins.attrNames cfg.localModels));
  lockedFile = pkgs.writeText "dispatcher-locked-settings.json" (builtins.toJSON lockedSettings);
  agentBrowserPackage =
    if cfg.agentBrowser.executablePath == null
    then cfg.agentBrowser.package
    else
      pkgs.symlinkJoin {
        name = "agent-browser";
        paths = [cfg.agentBrowser.package];
        nativeBuildInputs = [pkgs.makeWrapper];
        postBuild = let
          path = lib.escapeShellArg cfg.agentBrowser.executablePath;
        in
          lib.optionalString (lib.hasPrefix "/nix/store/" cfg.agentBrowser.executablePath) ''
            [ -x ${path} ] || { echo "programs.dispatcher.agentBrowser.executablePath is not executable: "${path} >&2; exit 1; }
          ''
          + "wrapProgram $out/bin/agent-browser --set-default AGENT_BROWSER_EXECUTABLE_PATH ${path}";
      };
  # Our own short discovery stub, not the package's: the upstream one is hidden
  # and tells agents to prefer agent-browser over every other browser tool. Its
  # guidance comes from `agent-browser skills get core` at run time, so the text
  # tracks the installed binary without being copied.
  agentBrowserSkillTree = ./agent-browser-skill;
  withAgentBrowserSkill = engine: base: subdir:
    if cfg.agentBrowser.package != null && hasEngine engine
    then import ./join-skill.nix {inherit pkgs;} "${engine}-skills-agent-browser" base subdir agentBrowserSkillTree
    else base;
  claudePluginDir = withAgentBrowserSkill "claude" ccPlugin "skills";
  piSkillsDir = withAgentBrowserSkill "pi" "${self}/adapters/core/skills" ".";
  pkgsFor = self.legacyPackages.${pkgs.stdenv.hostPlatform.system}.mkPackagesWith lockedFile piSkillsDir;
  refreshCommands = [
    "${pkgsFor.refresh-models}/bin/refresh-models"
    "${pkgsFor.refresh-scores}/bin/refresh-scores"
  ];
  # refresh-models finds cursor-agent on PATH, and neither scheduler's default
  # PATH reaches the user-installed copy.
  refreshPath = lib.concatStringsSep ":" [
    "${config.home.homeDirectory}/.local/bin"
    "${config.home.homeDirectory}/.nix-profile/bin"
    "/etc/profiles/per-user/${config.home.username}/bin"
    "/run/current-system/sw/bin"
    "/usr/bin"
    "/bin"
  ];
  refreshLog = "${config.home.homeDirectory}/Library/Logs/dispatcher-refresh.log";
  harnessLog = "${config.home.homeDirectory}/Library/Logs/dispatcher-refresh-harness.log";
  reapLog = "${config.home.homeDirectory}/Library/Logs/dispatcher-reap.log";
  hostMapLog = "${config.home.homeDirectory}/Library/Logs/dispatcher-host-map.log";
  superLog = "${config.home.homeDirectory}/Library/Logs/dispatcher-super.log";
  superSvc = cfg.superAgent.service.enable && cfg.superAgent.root != null;
  superWrapper = pkgs.writeShellScript "dispatcher-super-service" ''
    export SUPER_TMUX=${pkgs.tmux}/bin/tmux
    export SUPER_DISPATCHER=${pkgsFor.dispatcher}/bin/dispatcher
    export SUPER_CREW=${pkgsFor.crew}/bin/crew
    export SUPER_JQ=${pkgs.jq}/bin/jq
    export SUPER_PS=${
      if pkgs.stdenv.hostPlatform.isLinux
      then "${pkgs.procps}/bin/ps"
      else "/bin/ps"
    }
    ${lib.optionalString pkgs.stdenv.hostPlatform.isLinux "export SUPER_NOTIFY=${pkgs.libnotify}/bin/notify-send"}
    exec ${pkgs.bash}/bin/bash ${self}/nix/super-service.sh "$@"
  '';
  superArgv = verb: [
    "${superWrapper}"
    verb
    "--session"
    cfg.superAgent.service.tmuxSession
    "--root"
    cfg.superAgent.root
    "--engine"
    cfg.superAgent.service.engine
  ];
  # systemd expands `%` specifiers and `$` variables in ExecStart, so literal ones are doubled.
  superExecStart = verb:
    lib.replaceStrings ["%" "$"] ["%%" "$$"]
    (lib.concatMapStringsSep " " lib.escapeShellArg (superArgv verb));
  superTmuxTmpdir = cfg.superAgent.service.tmuxTmpdir;
  superLinuxEnv =
    ["PATH=${refreshPath}"]
    ++ lib.optional (superTmuxTmpdir != null) "TMUX_TMPDIR=${superTmuxTmpdir}";
  # A `%t` value is a systemd specifier that launchd cannot expand, so it is left unset.
  superDarwinEnv =
    {PATH = refreshPath;}
    // lib.optionalAttrs (superTmuxTmpdir != null && !lib.hasInfix "%t" superTmuxTmpdir) {
      TMUX_TMPDIR = superTmuxTmpdir;
    };
in {
  options.programs.dispatcher = {
    enable = lib.mkEnableOption "the dispatcher agent fan-out harness";

    profile = lib.mkOption {
      type = lib.types.enum ["work" "personal"];
      default = "personal";
      description = ''
        The machine's profile. Always emitted into the locked settings layer
        baked into the CLIs, read from there for the work+claude+deep rung
        and the work-only analytics MCP profile. Engine availability is
        `engines`, not this. A per-launch `DISPATCH_PROFILE` still overrides
        every layer.
      '';
    };

    engines = lib.mkOption {
      type = lib.types.nullOr (lib.types.nonEmptyListOf (lib.types.enum ["claude" "codex" "grok" "cursor" "pi" "agy"]));
      default = null;
      description = ''
        Engines this machine may dispatch, and gates the per-engine artifacts
        installed below. An engine must also be installed: the CLIs probe
        PATH before scaffolding. Set, it is emitted into the locked settings
        layer and wins over the user settings file's `engines`. Unset (the
        default), the locked layer omits the key, so the user settings file's
        value governs -- or, absent that too, all five engines are allowed at
        runtime. `null` also installs the codex, cursor, and agy artifacts below,
        since Nix cannot see which engines an out-of-store user file will
        enable. Set this to restrict the roster; the old default was
        `["claude" "pi"]`. An empty list is rejected by the type -- leave the
        option unset instead. A per-launch `DISPATCH_ENGINES` still overrides
        every layer.
      '';
    };

    fleetBudget = lib.mkOption {
      type = lib.types.nullOr lib.types.ints.unsigned;
      default = null;
      example = 8;
      description = ''
        Machine-wide fan-out budget: `dispatch` refuses a new lead when the
        tier weight of every live lead on this host (trivial=1, standard=2,
        deep=3, across all dispatchers) plus its own would exceed this, or when
        the 1-minute load average is above the core count. 0 disables both
        checks; `--ignore-budget` bypasses them per launch. Set, it is emitted
        into the locked settings layer. Unset (the default, 8 from the base
        defaults), the user settings file governs. A per-launch
        `DISPATCH_FLEET_BUDGET` still overrides every layer.
      '';
    };

    fleetBackfillAfter = lib.mkOption {
      type = lib.types.nullOr lib.types.ints.unsigned;
      default = null;
      example = 1200;
      description = ''
        Head-of-line protection for the machine-wide fleet hold queue: once the
        fleet hold at its head has waited this many seconds, only that head may
        be released among the holds that are not demoted. 0 protects the head
        from the start. Set, it is emitted into the locked settings layer. Unset
        (the default, 1200 from the base defaults), the user settings file
        governs.
      '';
    };

    fleetHeadTimeout = lib.mkOption {
      type = lib.types.nullOr lib.types.ints.unsigned;
      default = null;
      example = 900;
      description = ''
        A fleet hold that stays the due hold this many seconds without being
        released is demoted behind every non-demoted hold; demoted and due for
        another timeout, it is parked. 0 disables demotion. Set, it is emitted
        into the locked settings layer. Unset (the default, 900 from the base
        defaults), the user settings file governs.
      '';
    };

    grantRoots = lib.mkOption {
      type = lib.types.listOf (lib.types.strMatching "/[^:]*");
      default = [];
      example = ["/home/me/git"];
      description = ''
        Dirs under which `dispatch --add-dir` may grant a claude worker an
        extra directory. Always emitted into the locked settings layer baked
        into the CLIs (the user settings file cannot set this, only the
        locked layer or a per-launch `DISPATCH_GRANT_ROOTS` can). Empty, the
        default, refuses every --add-dir. A root must not be / or $HOME or an
        ancestor of it; secrets dirs inside a root stay refused.
      '';
    };

    repos = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf (lib.types.submodule {
        options = {
          slug = lib.mkOption {
            type = lib.types.strMatching "[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+";
            example = "noamsto/dispatcher";
            description = "The repo's `owner/repo`.";
          };
          pushUrl = lib.mkOption {
            type = lib.types.strMatching "[!-,.-~][!-~]*";
            example = "git@github.com:noamsto/dispatcher.git";
            description = "The one URL a headless worker of the repo may push to: printable ASCII without spaces, not starting with `-`.";
          };
        };
      }));
      default = null;
      example = {
        "/home/me/git/dispatcher" = {
          slug = "noamsto/dispatcher";
          pushUrl = "git@github.com:noamsto/dispatcher.git";
        };
      };
      description = ''
        The trusted push scope of each repo, keyed by the absolute path of
        its main checkout on this host, as `git worktree list` prints it
        (symlinks resolved, no trailing slash). `dispatch --headless` passes the
        entry to the worker's supervisor and refuses when the repo's origin
        push URL differs from it. Set, it lands as `repos` (`pushUrl` as
        `push_url`) in the locked settings layer, the only layer
        dispatch-config honours it from: a worker can write the user
        settings file and every git config it reaches. Unset (the default),
        no repo has a record.
      '';
    };

    repoTrackers = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf trackerValue);
      default = null;
      example = {"factify-inc/mono" = "linear:ENG";};
      description = ''
        Tracker for one GitHub repo. Keys are `owner/repo`, case-insensitive.
        A value is `github` or `linear:TEAM`. Set, it is emitted into the
        locked settings layer and merges per key with the user settings
        file's `repoTrackers` -- Nix wins for a key set here, the user file's
        entry for any other key still applies. Unset (the default), the
        locked layer omits the key and the user file governs alone. `dispatch`
        checks this before orgTrackers, then stamps `github`.
      '';
    };

    orgTrackers = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf trackerValue);
      default = null;
      example = {factify-inc = "linear:ENG";};
      description = ''
        Default tracker for every repo in a GitHub org. Keys are the org
        login, case-insensitive. Values match repoTrackers, and merge with
        the user settings file's `orgTrackers` the same way, per key. Used
        when the repo has no repoTrackers entry.
      '';
    };

    localModels = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf (lib.types.submodule {
        options = {
          baseUrl = lib.mkOption {
            type = lib.types.strMatching "https?://[^[:space:]]*[^/[:space:]]";
            example = "http://halo:13305/v1";
            description = "The endpoint's OpenAI-compatible base URL, without a trailing slash.";
          };
          contextWindow = lib.mkOption {
            type = lib.types.ints.positive;
            example = 131072;
            description = "The model's context window in tokens.";
          };
          maxConcurrent = lib.mkOption {
            type = lib.types.ints.positive;
            default = 1;
            description = "Concurrent dispatch workers allowed on this model.";
          };
          slotGroup = lib.mkOption {
            type = lib.types.nullOr (lib.types.strMatching "[A-Za-z0-9._-]+");
            default = null;
            example = "halo-llm";
            description = "Names the physical server slot this id shares with other ids (one lemond serving two models that evict each other). Ids with the same slotGroup are capped together, at the smallest maxConcurrent among them.";
          };
          maxTokens = lib.mkOption {
            type = lib.types.nullOr lib.types.ints.positive;
            default = null;
            example = 32768;
            description = ''
              pi's per-response output cap for this model, in tokens. Unset,
              pi's own default (16384) applies. Thinking tokens count against
              the cap.
            '';
          };
          input = lib.mkOption {
            type = lib.types.nullOr (lib.types.listOf (lib.types.enum ["text" "image"]));
            default = null;
            example = ["text" "image"];
            description = ''
              pi's input modalities for this model, passed through to
              `models.json`. Unset, pi registers the model as text-only, so a
              vision-capable endpoint never sees the screenshots a worker takes.
              The list must hold `"text"`; `"image"` is what makes it vision.
            '';
          };
          tiers = lib.mkOption {
            type = lib.types.nonEmptyListOf (lib.types.enum ["trivial" "standard" "deep"]);
            default = ["trivial" "standard"];
            description = "Tiers this model may serve.";
          };
          workerNotes = lib.mkOption {
            type = lib.types.nullOr lib.types.str;
            default = null;
            example = "- Run only targeted bats files locally.";
            description = "Worker-notes text replacing the shipped `local` lane profile body for this id alone. Unset, the shipped text is used. A laneProfiles entry matching this model replaces the profile wholesale, so this field is ignored there.";
          };
          reasoning = lib.mkOption {
            type = lib.types.nullOr lib.types.bool;
            default = null;
            description = "Whether the model reasons; pi sends no thinking control without it.";
          };
          thinkingFormat = lib.mkOption {
            type = lib.types.nullOr lib.types.nonEmptyStr;
            default = null;
            example = "qwen-chat-template";
            description = "pi's compat.thinkingFormat, e.g. `qwen-chat-template` or `qwen`.";
          };
          thinkingLevelMap = lib.mkOption {
            type = lib.types.nullOr (lib.types.attrsOf (lib.types.nullOr lib.types.str));
            default = null;
            description = "pi thinking level to provider value; null hides a level. Passed through.";
          };
          samplingParams = lib.mkOption {
            type = lib.types.nullOr (lib.types.attrsOf lib.types.anything);
            default = null;
            description = "pi samplingParams, passed through.";
          };
          samplingParamsByThinkingLevel = lib.mkOption {
            type = lib.types.nullOr (lib.types.attrsOf (lib.types.attrsOf lib.types.anything));
            default = null;
            description = "pi samplingParamsByThinkingLevel, passed through.";
          };
          effortThinking = lib.mkOption {
            type = lib.types.nullOr (lib.types.attrsOf (lib.types.enum ["off" "minimal" "low" "medium" "high" "xhigh" "max"]));
            default = null;
            example = {low = "off";};
            description = "Dispatch `--effort` rung to the pi thinking level launched; unlisted rungs map unchanged.";
          };
          reviewModel = lib.mkOption {
            type = lib.types.nullOr (lib.types.strMatching "[A-Za-z0-9][A-Za-z0-9._/@:-]*");
            default = null;
            example = "openrouter/@preset/ds-flash-1017:max";
            description = "pi model id the pi reviewer and critic subagents of a lead on this model run on instead of the local model, thinking suffix included. Unset keeps them on the lead's model.";
          };
        };
      }));
      default = null;
      example = {
        "lemonade/Qwen3.8-Flash-Next-MTP" = {
          baseUrl = "http://halo:13305/v1";
          contextWindow = 131072;
        };
      };
      description = ''
        Local pi models, served from your own endpoint. Keys are pi dispatch
        ids `<provider>/<model>`; a malformed key or an `openrouter` or
        `anthropic` provider fails the build. Size `maxConcurrent` for the endpoint's other
        consumers (chat bots, interactive sessions), which dispatch does not
        count. Set, each declared entry pins the fields it sets in the locked
        settings layer, so the user settings file cannot change them (object
        fields still merge per key with the user file's entry); it can
        still add other ids (the locked layer only governs the ids it
        declares), and for a pinned id it can still set `workerNotes`, which a
        module entry leaves out of the locked layer when unset here. Unset, the
        key is left out and the user file governs alone.
      '';
    };

    laneProfiles = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf (lib.types.submodule {
        options = {
          name = lib.mkOption {
            type = lib.types.strMatching "[A-Za-z0-9][A-Za-z0-9._-]*";
            example = "local";
            description = "The profile `dispatch` stamps on the task doc (`profile: <name>`) and looks its notes up by, in adapters/core/lane-profiles/<name>.md.";
          };
          notes = lib.mkOption {
            type = lib.types.nullOr lib.types.str;
            default = null;
            example = "- Run only targeted bats files locally.";
            description = "Inline notes body, replacing the shipped file for this profile. Unset, the shipped file is used; a profile with neither stamps the header and appends nothing.";
          };
        };
      }));
      default = null;
      example = {
        "pi/lemonade/*" = {name = "local";};
        claude = {name = "security";};
      };
      description = ''
        Lane profiles: harness-owned worker notes `dispatch` appends to a task
        doc from the engine and model it was given, so a lane's recurring rules
        are not re-authored per spec. Keys are globs over `<engine>/<model>` or
        the bare `<engine>`; a model-glob match is tried before an engine-glob
        one, and the longest matching key wins within a pass. A match replaces
        the built-in `local` profile (the one any `localModels` id takes with no
        entry here), which is also how a lane opts out of it: name another
        profile. Set, each entry lands in the locked settings layer and governs
        the glob it declares -- like `localModels` the merge is per key, so a
        user-file key for a more specific glob still wins selection; pin the glob
        you mean to win. Unset, the key is left out and the user file governs
        alone. Executor "personas" are out of scope: this is text and a header
        stamp, not a different way to run a model.
      '';
    };

    hosts = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf (lib.types.submodule {
        options = {
          ssh = lib.mkOption {
            type = lib.types.strMatching "[A-Za-z0-9_][A-Za-z0-9._@%+-]*";
            example = "noam@mini.local";
            description = "The ssh destination `crew remote-run` connects to: a user@host or an `~/.ssh/config` alias (use one for ports or jump hosts). Letters, digits and `._@%+-`, not starting with `-`.";
          };
          chrome = lib.mkOption {
            type = lib.types.nullOr lib.types.bool;
            default = null;
            example = true;
            description = "The host runs the owner's browser with Claude in Chrome, so `dispatch --host <name> --chrome` may send a Claude-in-Chrome worker there. Unset, `--chrome` to this host is refused.";
          };
          peer = lib.mkOption {
            type = lib.types.nullOr lib.types.bool;
            default = null;
            example = true;
            description = "Marks a peer dispatcher host for `crew stream`'s peer sync. The settings name must equal that host's short hostname (`uname -n` up to the first dot; on macOS often like `Noams-MacBook-Pro`).";
          };
          repos = lib.mkOption {
            type = lib.types.attrsOf (lib.types.strMatching "/[^[:cntrl:]]*");
            default = {};
            example = {"noamsto/dispatcher" = "/Users/noam/git/dispatcher";};
            description = "The host's clone of each repo it can run workers for: `owner/repo` to an absolute path without control characters.";
          };
        };
      }));
      default = null;
      example = {
        mini = {
          ssh = "noam@mini.local";
          repos."noamsto/dispatcher" = "/Users/noam/git/dispatcher";
        };
      };
      description = ''
        Remote hosts `dispatch --host <name>` can run a worker on, over ssh.
        Set, each entry lands in the locked settings layer and merges per host
        with the user file. Unset, the key is left out and the user file
        governs alone.
      '';
    };

    openrouter = {
      monthlyTarget = lib.mkOption {
        type = lib.types.nullOr lib.types.numbers.positive;
        default = null;
        example = 50;
        description = ''
          Monthly OpenRouter spend target in USD, tracked over the UTC
          calendar month. Set, it lands as `openrouter.monthlyUsd` in the
          locked settings layer; unset leaves the key out there too
          (`refresh-budget` still records pi's month-to-date spend, but no
          window gates it unless the user settings file sets one).
        '';
      };

      keyFile = lib.mkOption {
        type = lib.types.nullOr (lib.types.strMatching "/.*");
        default = null;
        example = "/run/agenix/openrouter";
        description = ''
          Absolute path to a file whose first line is an OpenRouter API key
          (e.g. an agenix/sops secret path). A string, never `types.path` --
          a path would copy the secret into the Nix store. Set, it lands as
          `openrouter.keyFile` in the locked settings layer (the user
          settings file cannot set this key); `refresh-budget` falls back to
          OPENROUTER_API_KEY when unset, then to pi's own OpenRouter login
          (`~/.pi/agent/auth.json` read-only, `.openrouter.key` for
          `type: "api_key"`, `.openrouter.access` for `type: "oauth"`, else
          `pi auth print-api-key --provider openrouter`, pi 0.83+,
          timeout-bounded). A set keyFile is exclusive:
          pi's login is never consulted.
        '';
      };
    };

    anthropic = {
      adminKeyFile = lib.mkOption {
        type = lib.types.nullOr (lib.types.strMatching "/.*");
        default = null;
        example = "/run/agenix/anthropic-admin";
        description = ''
          Absolute path to a file whose first line is an Anthropic Admin API
          key (e.g. an agenix/sops secret path). A string, never
          `types.path` -- a path would copy the secret into the Nix store.
          Set, it lands as `anthropic.adminKeyFile` in the locked settings
          layer (the user settings file cannot set this key). Unset, the key
          is left out.
        '';
      };
    };

    overseer = {
      autoRelaunch = lib.mkOption {
        type = lib.types.nullOr lib.types.bool;
        default = null;
        example = true;
        description = ''
          Whether the overseer session relaunches a dead dispatcher with
          `dispatcher --relaunch` without asking the human first. Set, it
          lands as `overseer.autoRelaunch` in the locked settings layer.
          Unset (the default, false from the base defaults), the user
          settings file governs.
        '';
      };

      autoStart = lib.mkOption {
        type = lib.types.nullOr lib.types.bool;
        default = null;
        example = true;
        description = ''
          Whether the overseer session may start a dispatcher with
          `dispatcher --spawn`, and relaunch a crew that has no launch
          record from the settings defaults. Set, it lands as
          `overseer.autoStart` in the locked settings layer. Unset (the
          default, false from the base defaults), the user settings file
          governs.
        '';
      };

      acceptTrust = lib.mkOption {
        type = lib.types.nullOr lib.types.bool;
        default = null;
        example = true;
        description = ''
          Whether the overseer session may accept Claude Code's
          workspace-trust dialog in a crew pane with
          `crew overseer trust <pane>`. Set, it lands as
          `overseer.acceptTrust` in the locked settings layer. Unset (the
          default, false from the base defaults), the user settings file
          governs.
        '';
      };

      digestEvery = lib.mkOption {
        type = lib.types.nullOr lib.types.ints.positive;
        default = null;
        example = 14400;
        description = ''
          Seconds between the overseer's periodic fleet digests. Set, it
          lands as `overseer.digestEvery` in the locked settings layer.
          Unset (the default, 14400 from the base defaults), the user
          settings file governs.
        '';
      };

      root = lib.mkOption {
        type = lib.types.nullOr (lib.types.strMatching "/.*");
        default = null;
        example = "/home/user/git";
        description = ''
          The absolute path of the folder that holds your repos, used by
          the standalone `overseer` command as its working directory. Set,
          it lands as `overseer.root` in the locked settings layer. Unset
          (the default), the command falls back to the first
          `CREW_SWEEP_ROOTS` entry, then `$HOME`.
        '';
      };
    };

    superAgent = {
      remoteControl = lib.mkOption {
        type = lib.types.nullOr lib.types.bool;
        default = null;
        example = true;
        description = ''
          Whether the claude `dispatcher --super` launch passes
          `--remote-control`, so the super agent is reachable from the
          Claude apps. Set, it lands as `superAgent.remoteControl` in the
          locked settings layer. Unset (the default, false from the base
          defaults), the user settings file governs.
        '';
      };

      homeHost = lib.mkOption {
        type = lib.types.nullOr (lib.types.strMatching "[A-Za-z0-9][A-Za-z0-9-]*");
        default = null;
        example = "houston";
        description = ''
          The one host `dispatcher --super` runs on, as the short host
          name. Set, it lands as `superAgent.homeHost` in the locked
          settings layer. Unset (the default), the super agent may run on
          any host and the user settings file governs.
        '';
      };

      sessionName = lib.mkOption {
        type = lib.types.nullOr (lib.types.addCheck (lib.types.strMatching "[^-[:cntrl:]][^[:cntrl:]]{0,79}") (s: !lib.any (c: lib.hasInfix c s) c1));
        default = null;
        example = "super phone";
        description = ''
          The Remote Control session name of the super agent, at most 80
          bytes (UTF-8), not starting with `-`, no control characters (C1
          included). Set, it lands as `superAgent.sessionName` in the
          locked settings layer. Unset (the default, `super · <host>`), the user
          settings file governs.
        '';
      };

      root = lib.mkOption {
        type = lib.types.nullOr (lib.types.strMatching "/.*");
        default = null;
        example = "/home/user/git";
        description = ''
          The absolute path of the folder `dispatcher --super` switches
          into before it checks the launch folder. Set, it lands as
          `superAgent.root` in the locked settings layer. Unset (the
          default), the super agent runs in the folder it was launched
          from.
        '';
      };

      mcp = lib.mkOption {
        type = lib.types.nullOr (lib.types.listOf (lib.types.strMatching "[A-Za-z0-9_-]+"));
        default = null;
        example = ["claudeai" "sentry"];
        description = ''
          MCP the `dispatcher --super` session loads, the same words as a
          `dispatcherMcp` value (`claudeai`, `analytics`, an `mcpServers`
          name). The super agent runs outside any repo, so `dispatcherMcp`
          never matches it. An unknown name fails `dispatch-config`. Set, it
          lands as `superAgent.mcp` in the locked settings layer. Unset (the
          default), the user settings file governs, and with no value there
          the super session stays lean.
        '';
      };

      service = {
        enable = lib.mkOption {
          type = lib.types.bool;
          default = false;
          example = true;
          description = ''
            Keep the super agent's tmux session running in the background:
            a systemd user service starts it at login (or boot, with
            `loginctl enable-linger`), and a five-minute timer re-creates it
            if it vanished. On Darwin, a launchd agent runs the same watch
            every 300 seconds. Needs `superAgent.root`. Attach with
            `tmux attach -t <tmuxSession>`.
          '';
        };

        tmuxSession = lib.mkOption {
          type = lib.types.strMatching "[A-Za-z0-9_-]+";
          default = "super";
          example = "super";
          description = ''
            The tmux session the service keeps running, letters, digits,
            `_` and `-`.
          '';
        };

        engine = lib.mkOption {
          type = lib.types.enum ["claude" "pi"];
          default = "claude";
          description = ''
            The engine `dispatcher --super` launches in the session.
          '';
        };

        tmuxTmpdir = lib.mkOption {
          type = lib.types.nullOr lib.types.str;
          default = "%t";
          example = "/tmp";
          description = ''
            The `TMUX_TMPDIR` the service runs tmux with. The default `%t`
            is the systemd runtime directory (`/run/user/<uid>`), where Home
            Manager's secure socket and your login shell's tmux server live.
            It must match the `TMUX_TMPDIR` of the shell you attach from.
            `null` leaves tmux's default socket.
          '';
        };
      };
    };

    anthropicCredits = lib.mkOption {
      type = lib.types.nullOr (lib.types.submodule {
        options = let
          isoDate = lib.types.strMatching "[0-9]{4}-[0-9]{2}-[0-9]{2}(T[0-9]{2}:[0-9]{2}(:[0-9]{2}([.][0-9]+)?)?(Z|[+-][0-9]{2}:[0-9]{2})?)?";
        in {
          balanceUsd = lib.mkOption {
            type = lib.types.numbers.positive;
            example = 200;
            description = "Credit balance in USD as of `asOf`, read off the Anthropic Console.";
          };
          expires = lib.mkOption {
            type = isoDate;
            example = "2026-11-17";
            description = "When the grant expires: an ISO-8601 date (00:00 UTC) or datetime.";
          };
          asOf = lib.mkOption {
            type = isoDate;
            example = "2026-10-25";
            description = "When `balanceUsd` was read: an ISO-8601 date or datetime, before `expires`.";
          };
        };
      });
      default = null;
      description = ''
        The prepaid Anthropic API credit pi's direct `anthropic/*` models
        draw on. Set, it lands as `anthropicCredits = {balance_usd, expires,
        as_of}` in the locked settings layer; `refresh-budget` then estimates
        the remainder from pi's own session spend since `asOf`, and `dispatch`
        admits the direct `anthropic/claude-*` class patterns on pi only while
        credit remains and before `expires`. The estimate counts only the
        spend this host's pi recorded, so set it on one host (a `dispatch
        --host` launch never admits the credit patterns). Spend outside pi is
        unseen, so update `asOf` and `balanceUsd` after checking the Console.
        Unset, the key is left out and the user settings file governs alone.
      '';
    };

    refresh = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = ''
          Run `refresh-models` and `refresh-scores` once a day without a
          dispatcher session, so the model and score caches do not go stale
          between sessions: a systemd user timer on Linux, a launchd agent on
          Darwin. Set false to schedule no refresh run (the reap timer is separate).
        '';
      };

      interval = lib.mkOption {
        type = lib.types.str;
        default = "daily";
        example = "*-*-* 06:00:00";
        description = ''
          systemd `OnCalendar` value for the Linux timer. The Darwin agent
          always runs once a day, at midnight.
        '';
      };
    };

    refreshHarness = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = ''
          Run `refresh-harness` once a week without a dispatcher session: it
          reports engine features the dispatcher does not use yet and writes
          the harness report under the crew data dir. A systemd user timer on
          Linux, a launchd agent on Darwin. Set false to schedule nothing.
        '';
      };

      interval = lib.mkOption {
        type = lib.types.str;
        default = "weekly";
        example = "Mon *-*-* 06:00:00";
        description = ''
          systemd `OnCalendar` value for the Linux timer. The Darwin agent
          always runs on Mondays, at midnight.
        '';
      };
    };

    reap = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = ''
          Reclaim finished workers' windows and worktrees machine-wide without
          a dispatcher session: a systemd user timer on Linux, a launchd agent
          on Darwin, running `crew reap --fleet` over every repo with a crew
          bus, then `crew cleanup --auto --fleet` unless `cleanup.auto` is
          false. Set false to schedule nothing.
        '';
      };

      interval = lib.mkOption {
        type = lib.types.str;
        default = "*:0/10";
        example = "*-*-* 06:00:00";
        description = ''
          systemd `OnCalendar` value for the Linux timer. The Darwin agent
          always runs every 10 minutes.
        '';
      };
    };

    hostMap = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = ''
          Keep the live host map fresh without a dispatcher session: a systemd
          user timer on Linux, a launchd agent on Darwin, running
          `crew hosts --refresh`. Set false to schedule nothing.
        '';
      };

      interval = lib.mkOption {
        type = lib.types.str;
        default = "*:0/10";
        example = "*-*-* 06:00:00";
        description = ''
          systemd `OnCalendar` value for the Linux timer. The Darwin agent
          always runs every 10 minutes.
        '';
      };

      sshAuthSock = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "%t/ssh-agent";
        description = ''
          Linux systemd unit only: sets `SSH_AUTH_SOCK` so the timer's
          BatchMode ssh can authenticate. Darwin ignores it, since launchd
          inherits the system agent socket and does not expand `%t`. Unset,
          the key must be usable without an interactive agent.
        '';
      };
    };

    cleanup.auto = lib.mkOption {
      type = lib.types.nullOr lib.types.bool;
      default = null;
      description = ''
        Whether `crew cleanup --auto` archives and removes stale, settled
        worktrees. Set, it lands as `cleanup.auto` in the locked settings
        layer; set false, the reap timer also stops running it. Unset (the
        default), the base default (true) applies and the user settings file
        can turn it off.
      '';
    };

    policy.defaults = lib.mkOption {
      type = lib.types.nullOr (lib.types.listOf (lib.types.enum ["merge-on-green" "follow-ups"]));
      default = null;
      example = ["merge-on-green" "follow-ups"];
      description = ''
        Standing-policy presets every repo holds unless it detached them.
        Rollout order: `follow-ups` is the base default and keeps today's
        behaviour; add `merge-on-green` only when the hand-merge repos have
        detached it, since an existing repo without a tombstone counts as
        new. Detach records are per host and per checkout, so detach in every
        clone on every host first. Set, it lands as `policy.defaults` in the
        locked settings layer and replaces the list, so keep `follow-ups` in
        it. Unset (the default), the key is omitted and
        the user settings file or the base default applies.
      '';
    };

    workerDeniedMcpServers = lib.mkOption {
      type = lib.types.nullOr (lib.types.listOf (lib.types.strMatching "[A-Za-z0-9_-]+"));
      default = null;
      example = ["plugin_hm_playwright" "plugin_hm_firefox-devtools"];
      description = ''
        MCP servers that Claude workers get as `permissions.deny`
        `mcp__<server>__*` rules in their worker-only settings layer, so a
        worker never drives the owner's interactive browser. `<server>` is the
        server part of a tool name `mcp__<server>__<tool>`; a plugin's server
        is `plugin_<plugin>_<server>`. Set, it lands in the locked layer and
        replaces the list (the base default in adapters/core/defaults.json
        covers `plugin_hm_playwright` and `plugin_hm_firefox-devtools`;
        include the defaults to extend it).
        Unset, the locked layer omits the key.
      '';
    };

    chrome = lib.mkOption {
      type = lib.types.nullOr lib.types.bool;
      default = null;
      example = true;
      description = ''
        Launch the claude `dispatcher` session with `--chrome` (Claude in
        Chrome, the owner's authenticated browser). Set, it lands as
        `dispatcherChrome` in the locked layer; unset, the key is omitted and
        the base default (off) applies. Workers never inherit it: a claude
        worker opts in per task with `dispatch --chrome`.
      '';
    };

    dispatcherMcp = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf (lib.types.listOf (lib.types.strMatching "[A-Za-z0-9_-]+")));
      default = null;
      example = {
        "factify-inc" = ["claudeai"];
        "factify-inc/mono" = ["claudeai" "analytics"];
        "noamsto/toddl" = ["sentry" "posthog"];
      };
      description = ''
        MCP the `dispatcher` session loads per project, on every engine. Its
        default launch is lean: no claude.ai connectors and no MCP servers.
        Keys are `owner/repo` or an org login, case-insensitive; the repo
        entry wins over its org's, and an empty list keeps a repo lean under
        an opted-in org. Each value is a list of:
        - `claudeai` (claude only): every claude.ai connector (they load all
          or none; it also skips `--strict-mcp-config`, so user- and
          project-scope MCP servers return too);
        - `analytics` (claude only): the generated `--mcp analytics` config;
        - an `mcpServers` catalog name (see `mcpServers`): that remote server,
          as a generated `--mcp-config` file on claude, a generated `-e`
          extension on pi, `-c mcp_servers.<name>.*` overrides on codex.
          cursor has no verified per-launch MCP config, so its launch warns
          and loads none.
        An unknown name fails `dispatch-config`, and so the launch. Workers
        never inherit these; a worker opts in per dispatch with
        `dispatch --mcp <name>`. Set, it lands as `dispatcherMcp` in the
        locked layer and merges per key with the user settings file's; unset,
        the locked layer omits the key.
      '';
    };

    mcpServers = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf (lib.types.submodule {
        options = {
          url = lib.mkOption {
            type = lib.types.strMatching "https://[^[:space:][:cntrl:]\"'\\\\]+";
            description = "The server's streamable-HTTP endpoint (https only).";
          };
          description = lib.mkOption {
            type = lib.types.nullOr (lib.types.strMatching "[^[:cntrl:]]{0,200}");
            default = null;
            description = "One line (at most 200 characters) on what the server offers; pi lists it in the system prompt.";
          };
          headers = lib.mkOption {
            type = lib.types.nullOr (lib.types.attrsOf lib.types.str);
            default = null;
            example = {Authorization = "Bearer \${GRAFANA_TOKEN}";};
            description = ''
              Request headers. A value is only an env reference
              (`''${NAME}`, optionally after one scheme word such as
              `Bearer `) or a `!command` (pi only), never a literal secret.
              Omit for OAuth servers.
            '';
          };
        };
      }));
      default = null;
      example = {
        grafana = {
          url = "https://mcp.grafana.example/mcp";
          description = "Grafana dashboards and alerts";
        };
      };
      description = ''
        The named catalog of remote MCP servers that `dispatcherMcp` and
        `dispatch --mcp` pick from. The base default (adapters/core/defaults.json)
        ships `sentry`, `posthog` and `elevenlabs` (all OAuth: sign in once from
        the session, e.g. pi's `/mcp`); entries here add servers or override
        a default (an override restates its `url`). Names are letters, digits, `_` and `-`
        (`claudeai` and `analytics` are reserved). Set, it lands as
        `mcpServers` in the locked layer; unset, the locked layer omits the
        key.
      '';
    };

    agentBrowser = {
      package = lib.mkOption {
        type = lib.types.nullOr lib.types.package;
        default = pkgs.agent-browser;
        defaultText = lib.literalExpression "pkgs.agent-browser";
        description = ''
          The headless browser CLI workers use for browser-check acceptance
          items; the worker protocol depends on it. Null installs nothing.
        '';
      };

      executablePath = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default =
          if pkgs.stdenv.hostPlatform.isLinux
          then lib.getExe pkgs.chromium
          else if pkgs.stdenv.hostPlatform.system == "aarch64-darwin"
          then "${pkgs.playwright-driver.components.chromium}/chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"
          else null;
        defaultText = lib.literalExpression ''
          if isLinux then lib.getExe pkgs.chromium
          else if system == "aarch64-darwin" then "''${pkgs.playwright-driver.components.chromium}/chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"
          else null
        '';
        description = ''
          Browser binary for agent-browser. It finds no browser on its own
          unless `agent-browser install` downloaded Chrome for Testing into
          ~/.agent-browser/browsers or a system Chrome exists (darwin:
          /Applications; Linux: chromium/google-chrome on PATH). This points it
          at a Nix-provided Chromium instead (nixpkgs chromium is Linux-only;
          on aarch64-darwin, Playwright's Chrome for Testing). Null leaves the
          binary unwrapped (then run `agent-browser install` once). A
          `/nix/store` path is checked to be executable at build time (a host
          path is not visible in the build sandbox, so it is not). The wrapper
          uses `--set-default`, so an exported
          `AGENT_BROWSER_EXECUTABLE_PATH` still wins.
        '';
      };
    };

    claudePluginDir = lib.mkOption {
      type = lib.types.str;
      readOnly = true;
      default = "${claudePluginDir}";
      description = ''
        Pass to claude via --plugin-dir. Read-only; consumers reference it
        rather than reconstructing the store path.
      '';
    };

    lockedSettingsFile = lib.mkOption {
      type = lib.types.path;
      readOnly = true;
      default = lockedFile;
      description = ''
        The generated locked settings layer, baked into `dispatch-config` and
        every CLI that resolves settings through it. Read-only; consumers
        reference it rather than reconstructing the store path.
      '';
    };

    userSettings = lib.mkOption {
      type = lib.types.nullOr (lib.types.strMatching "/.*");
      default = null;
      example = "/home/me/nix-config/home/ai/dispatcher/settings.json";
      description = ''
        Path to the user settings file, symlinked to
        `''${XDG_CONFIG_HOME:-~/.config}/dispatcher/settings.json` via
        `mkOutOfStoreSymlink`. A string, never `types.path` -- a path would
        copy it into the Nix store. The target file is not created; point
        this at a file your own dotfiles already manage. Unset (the default),
        no symlink is made and `dispatch-config` reads whatever, if anything,
        already lives at that path.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = !cfg.superAgent.service.enable || cfg.superAgent.root != null;
        message = "programs.dispatcher.superAgent.service: superAgent.root must be set; the service keeps the super agent's tmux session in that folder.";
      }
      {
        assertion = !cfg.superAgent.service.enable || cfg.superAgent.root != config.home.homeDirectory;
        message = "programs.dispatcher.superAgent.service: superAgent.root must not be the home directory; pick the folder the super agent works from.";
      }
      {
        assertion = badLocalModelKeys == [];
        message = "programs.dispatcher.localModels: invalid id(s) ${lib.concatStringsSep ", " badLocalModelKeys} -- keys are <provider>/<model> (letters, digits, \".\", \"_\", \"-\", \"/\"; provider not openrouter or anthropic); dispatch-config would refuse them at runtime, taking every dispatch down.";
      }
      {
        assertion = badAnthropicCredits == [];
        message = "programs.dispatcher.anthropicCredits: ${lib.concatStringsSep "; " badAnthropicCredits} -- dispatch-config would drop the grant at runtime, so pi's direct anthropic/* ids would never be admitted.";
      }
      {
        assertion = badMcpServers == [];
        message = "programs.dispatcher.mcpServers: invalid name(s) or header(s) ${lib.concatStringsSep ", " badMcpServers} -- names are letters, digits, \"_\", \"-\" (not claudeai or analytics); a header value is an env reference (\"\${NAME}\" or \"Bearer \${NAME}\") or a \"!command\", never a literal; dispatch-config would refuse them at runtime, taking every dispatch down.";
      }
      {
        assertion = badHostNames == [];
        message = "programs.dispatcher.hosts: invalid host name(s) ${lib.concatStringsSep ", " badHostNames} -- names are letters, digits, \".\", \"_\", \"-\", starting with a letter or digit; dispatch-config would refuse them at runtime, taking every dispatch down.";
      }
      {
        assertion = badHostRepoKeys == [];
        message = "programs.dispatcher.hosts: invalid repo key(s) ${lib.concatStringsSep ", " badHostRepoKeys} -- keys are <owner>/<repo> (letters, digits, \".\", \"_\", \"-\"); dispatch-config would refuse them at runtime, taking every dispatch down.";
      }
      {
        assertion = badRepoPaths == [];
        message = "programs.dispatcher.repos: invalid path key(s) ${lib.concatStringsSep ", " badRepoPaths} -- keys are the normalized absolute path of a main checkout (no trailing \"/\", \"//\", \".\" or \"..\"), without control characters; dispatch-config would refuse them at runtime, taking every dispatch down.";
      }
      {
        assertion = badEffortThinking == [];
        message = "programs.dispatcher.localModels: invalid effortThinking rung(s) ${lib.concatStringsSep ", " badEffortThinking} -- rungs are ${lib.concatStringsSep ", " effortRungs}; dispatch-config would refuse them at runtime, taking every dispatch down.";
      }
      {
        assertion = badLocalModelInputs == [];
        message = "programs.dispatcher.localModels: invalid input list(s) ${lib.concatStringsSep ", " badLocalModelInputs} -- input is a non-empty list of distinct \"text\"/\"image\" values holding \"text\"; dispatch-config would refuse them at runtime, taking every dispatch down.";
      }
    ];

    # One `home` attrset, not four `home.*` assignments — statix flags the
    # repeated key.
    home = {
      packages = [pkgsFor.crew pkgsFor.crew-dash pkgsFor.dispatch pkgsFor.dispatch-resume pkgsFor.dispatcher pkgsFor.refresh-scores pkgsFor.refresh-budget pkgsFor.refresh-models pkgsFor.refresh-harness pkgsFor.pr-watch pkgsFor.reviewer-roster pkgsFor.permission-check pkgsFor.dispatch-config pkgsFor.overseer pkgsFor.completions] ++ lib.optional (cfg.agentBrowser.package != null) agentBrowserPackage;

      sessionVariables = {
        # Exported, not merely baked into the CLIs. The `dispatcher` slash
        # command and the cursor rule are markdown an agent reads live and
        # resolves through its Bash tool, which a build-time substitution into
        # the shell scripts cannot reach. Each plugin also ships a protocols/
        # copy as the fallback when this is unset (a non-Nix install). Override
        # it in your shell to iterate on a checkout without rebuilding.
        # #184/#193: dispatch / dispatch-resume recompute the built-in
        # protocol revision as a content hash of the files actually in
        # $PROTOCOL_DIR, so a checkout override that drifted from the build
        # aborts with an actionable message rather than silently running
        # workers against an old protocol contract. #303: a stale value held
        # by a long-lived shell or tmux server after a rebuild is a store path
        # from the previous build; dispatch / dispatch-resume / dispatcher
        # detect that by content, ignore it with a notice and use their baked
        # directory. The export stays because the markdown reads it. There is
        # no committed PROTOCOL_REV file to regenerate.
        DISPATCHER_PROTOCOL_DIR = "${self}/adapters/core/protocols";
        DISPATCHER_REVIEWERS_DIR = "${self}/adapters/core/reviewers";
        DISPATCHER_CRITICS_DIR = "${self}/adapters/core/critics";
        # pi only: the other three load the harness skills from their own
        # adapter trees, so pi is the one engine dispatch has to hand a path.
        DISPATCHER_SKILLS_DIR = "${piSkillsDir}";
      };

      # Cursor has no plugin format — loose files are the only channel. The .mdc
      # rule is silently ignored without `alwaysApply: true` frontmatter, which
      # the shipped file provides.
      file = lib.optionalAttrs (hasEngine "cursor") {
        ".cursor/rules/dispatcher.mdc".source = "${self}/adapters/cursor/rules/dispatcher.mdc";
        ".cursor/commands" = {
          source = "${self}/adapters/cursor/commands";
          recursive = true;
        };
        # ".cursor/skills" is NOT claimed here: it's a shared namespace with
        # other producers (like another module already installing aeye's
        # skills there). A whole-directory `source` would conflict with
        # theirs the moment ours is non-empty. Individual skills are
        # symlinked in by the activation script below instead.
        #
        # The protocols tell a cursor worker to fall back to the roster copy
        # beside commands/ whenever the exported variable is unset, so both
        # rosters have to exist there and not only in the store.
        ".cursor/reviewers" = {
          source = "${self}/adapters/cursor/reviewers";
          recursive = true;
        };
        ".cursor/critics" = {
          source = "${self}/adapters/cursor/critics";
          recursive = true;
        };
        ".cursor/protocols" = {
          source = "${self}/adapters/cursor/protocols";
          recursive = true;
        };
      };

      # Codex loads plugins ONLY from a real directory under
      # ~/.codex/plugins/cache. A symlinked tree reports "installed, enabled" in
      # `codex plugin list` while its skills never reach the model — hence
      # cp -rL. chmod lets the next switch replace the read-only store copy.
      #
      # The matching [marketplaces.dispatcher] /
      # [plugins."dispatcher@dispatcher"] stanzas in ~/.codex/config.toml are
      # hand-managed (no store path, so not Nix's) — see README. The adapter is
      # inert without them.
      activation =
        lib.optionalAttrs (hasEngine "codex") {
          dispatcherCodexPlugin = lib.hm.dag.entryAfter ["writeBoundary"] ''
            run rm -rf "$HOME/${codexCache}"
            run mkdir -p "$HOME/${codexCache}"
            run cp -rL ${codexPlugin} "$HOME/${codexCache}/${codexVersion}"
            run chmod -R u+w "$HOME/${codexCache}"
            ${lib.optionalString (cfg.agentBrowser.package != null) ''run cp -rL ${agentBrowserSkillTree}/agent-browser "$HOME/${codexCache}/${codexVersion}/skills/"''}
            ${lib.optionalString (cfg.agentBrowser.package != null) ''run chmod -R u+w "$HOME/${codexCache}/${codexVersion}/skills/agent-browser"''}
          '';
        }
        // lib.optionalAttrs (hasEngine "agy") {
          dispatcherAgyPlugin = lib.hm.dag.entryAfter ["writeBoundary"] ''
            run rm -rf "$HOME/.gemini/config/plugins/dispatcher"
            run mkdir -p "$HOME/.gemini/config/plugins"
            run cp -rL ${agyPlugin} "$HOME/.gemini/config/plugins/dispatcher"
            run chmod -R u+w "$HOME/.gemini/config/plugins/dispatcher"
            ${lib.optionalString (cfg.agentBrowser.package != null) ''run cp -rL ${agentBrowserSkillTree}/agent-browser "$HOME/.gemini/config/plugins/dispatcher/skills/"''}
            ${lib.optionalString (cfg.agentBrowser.package != null) ''run chmod -R u+w "$HOME/.gemini/config/plugins/dispatcher/skills/agent-browser"''}
          '';
        }
        // lib.optionalAttrs (hasEngine "cursor") {
          # ~/.cursor/skills is a shared namespace another module also links
          # individual skills into (see the ".cursor/skills" comment above), so
          # this links each of ours in under its own name rather than claiming
          # the whole directory. `ln -sfn` (not `home.file`) makes it idempotent
          # across activations and lets a store-path bump repoint an existing
          # link. Each link keeps the skill's literal directory name, since
          # that's the name the protocol docs and skill invocations resolve it
          # by (e.g. "spec-plan-critic", not "dispatcher-spec-plan-critic").
          dispatcherCursorSkills = lib.hm.dag.entryAfter ["writeBoundary"] ''
            skills_dir="$HOME/.cursor/skills"
            run mkdir -p "$skills_dir"
            ab_link="$skills_dir/agent-browser"
            case "$(readlink "$ab_link" 2>/dev/null)" in
              /nix/store/*-agent-browser-skill/agent-browser) ab_ours=1 ;;
              *) ab_ours= ;;
            esac
            ${
              if cfg.agentBrowser.package != null
              then ''
                if [ -n "$ab_ours" ] || { [ ! -e "$ab_link" ] && [ ! -L "$ab_link" ]; }; then
                  run ln -sfn "${agentBrowserSkillTree}/agent-browser" "$ab_link"
                else
                  echo "agent-browser skill: $ab_link is owned elsewhere, leaving it" >&2
                fi''
              else ''
                # Package turned off: drop only our own link, never another producer's.
                if [ -n "$ab_ours" ]; then run rm -f "$ab_link"; fi''
            }
            ${lib.concatMapStrings (name: "run ln -sfn \"${self}/adapters/cursor/skills/${name}\" \"$skills_dir/${name}\"\n") (builtins.attrNames (lib.filterAttrs (_: t: t == "directory") (builtins.readDir "${self}/adapters/cursor/skills")))}'';
        };
    };

    # Each command may fail alone (cursor-agent missing must not skip scores),
    # so systemd's `-` prefix and the `;` in the launchd shell both run the
    # second one regardless.
    systemd.user = lib.optionalAttrs ((cfg.refresh.enable || cfg.reap.enable || cfg.hostMap.enable || cfg.refreshHarness.enable || superSvc) && pkgs.stdenv.hostPlatform.isLinux) (lib.mkMerge [
      (lib.optionalAttrs cfg.refresh.enable {
        services.dispatcher-refresh = {
          Unit.Description = "Refresh the dispatcher model and score caches";
          # A switch must not block on, or restart, a running refresh; the timer runs the new unit.
          Unit."X-SwitchMethod" = "keep-old";
          Service = {
            Type = "oneshot";
            Environment = ["PATH=${refreshPath}"];
            ExecStart = map (command: "-${command}") refreshCommands;
          };
        };
        timers.dispatcher-refresh = {
          Unit.Description = "Daily refresh of the dispatcher model and score caches";
          Timer = {
            OnCalendar = cfg.refresh.interval;
            Persistent = true;
            RandomizedDelaySec = "1h";
          };
          Install.WantedBy = ["timers.target"];
        };
      })
      (lib.optionalAttrs cfg.reap.enable {
        services.dispatcher-reap = {
          Unit.Description = "Reclaim landed workers' windows and worktrees machine-wide";
          # A switch must not block on, or restart, a running reap; the timer runs the new unit.
          Unit."X-SwitchMethod" = "keep-old";
          Service = {
            Type = "oneshot";
            Environment = ["PATH=${refreshPath}" "CREW_RATE_AUTOSWEEP=sync"];
            TimeoutStartSec = "1h";
            ExecStart =
              if cleanupAuto
              then ["-${pkgsFor.crew}/bin/crew reap --fleet --quiet --no-wait" "${pkgsFor.crew}/bin/crew cleanup --auto --fleet"]
              else ["${pkgsFor.crew}/bin/crew reap --fleet --quiet --no-wait"];
          };
        };
        timers.dispatcher-reap = {
          Unit.Description = "Periodic machine-wide reap of landed workers";
          Timer = {
            OnCalendar = cfg.reap.interval;
            Persistent = true;
            RandomizedDelaySec = "1min";
          };
          Install.WantedBy = ["timers.target"];
        };
      })
      (lib.optionalAttrs cfg.hostMap.enable {
        services.dispatcher-host-map = {
          Unit.Description = "Refresh the live host map";
          # A switch must not block on, or restart, a running refresh; the timer runs the new unit.
          Unit."X-SwitchMethod" = "keep-old";
          Service = {
            Type = "oneshot";
            Environment = ["PATH=${refreshPath}"] ++ lib.optional (cfg.hostMap.sshAuthSock != null) "SSH_AUTH_SOCK=${cfg.hostMap.sshAuthSock}";
            TimeoutStartSec = "5min";
            ExecStart = ["-${pkgsFor.crew}/bin/crew hosts --refresh --quiet"];
          };
        };
        timers.dispatcher-host-map = {
          Unit.Description = "Periodic refresh of the live host map";
          Timer = {
            OnCalendar = cfg.hostMap.interval;
            Persistent = true;
            RandomizedDelaySec = "1min";
          };
          Install.WantedBy = ["timers.target"];
        };
      })
      (lib.optionalAttrs cfg.refreshHarness.enable {
        services.dispatcher-refresh-harness = {
          Unit.Description = "Report new engine harness features the dispatcher does not use";
          # A switch must not block on, or restart, a running report; the timer runs the new unit.
          Unit."X-SwitchMethod" = "keep-old";
          Service = {
            Type = "oneshot";
            Environment = ["PATH=${refreshPath}"];
            ExecStart = ["-${pkgsFor.refresh-harness}/bin/refresh-harness"];
          };
        };
        timers.dispatcher-refresh-harness = {
          Unit.Description = "Weekly harness-feature check";
          Timer = {
            OnCalendar = cfg.refreshHarness.interval;
            Persistent = true;
            RandomizedDelaySec = "1h";
          };
          Install.WantedBy = ["timers.target"];
        };
      })
      (lib.optionalAttrs superSvc {
        services.dispatcher-super = {
          Unit.Description = "Keep the super agent's tmux session running";
          # A switch must not restart a running ensure; the tmux session outlives the unit.
          Unit."X-SwitchMethod" = "keep-old";
          Service = {
            Type = "oneshot";
            RemainAfterExit = true;
            KillMode = "process";
            Environment = superLinuxEnv;
            ExecStart = superExecStart "ensure";
          };
          Install.WantedBy = ["default.target"];
        };
        services.dispatcher-super-watch = {
          Unit.Description = "Re-create the super agent's tmux session and notice stalled workers";
          Unit.After = ["dispatcher-super.service"];
          Service = {
            Type = "oneshot";
            KillMode = "process";
            Environment = superLinuxEnv;
            ExecStart = superExecStart "watch";
          };
        };
        timers.dispatcher-super-watch = {
          Unit.Description = "Every five minutes, watch the super agent's tmux session";
          Timer = {
            OnBootSec = "5min";
            OnUnitActiveSec = "5min";
          };
          Install.WantedBy = ["timers.target"];
        };
      })
    ]);

    launchd.agents = lib.optionalAttrs ((cfg.refresh.enable || cfg.reap.enable || cfg.hostMap.enable || cfg.refreshHarness.enable || superSvc) && pkgs.stdenv.hostPlatform.isDarwin) (lib.mkMerge [
      (lib.optionalAttrs cfg.refresh.enable {
        dispatcher-refresh = {
          enable = true;
          config = {
            ProgramArguments = ["/bin/sh" "-c" (lib.concatStringsSep "; " refreshCommands)];
            EnvironmentVariables.PATH = refreshPath;
            StandardOutPath = refreshLog;
            StandardErrorPath = refreshLog;
            StartCalendarInterval = [
              {
                Hour = 0;
                Minute = 0;
              }
            ];
            RunAtLoad = false;
          };
        };
      })
      (lib.optionalAttrs cfg.reap.enable {
        dispatcher-reap = {
          enable = true;
          config = {
            ProgramArguments = [
              "/bin/sh"
              "-c"
              (
                "${pkgsFor.crew}/bin/crew reap --fleet --quiet --no-wait"
                + lib.optionalString cleanupAuto "; ${pkgsFor.crew}/bin/crew cleanup --auto --fleet"
              )
            ];
            EnvironmentVariables.PATH = refreshPath;
            EnvironmentVariables.CREW_RATE_AUTOSWEEP = "sync";
            StandardOutPath = reapLog;
            StandardErrorPath = reapLog;
            StartInterval = 600;
            RunAtLoad = false;
          };
        };
      })
      (lib.optionalAttrs cfg.hostMap.enable {
        dispatcher-host-map = {
          enable = true;
          config = {
            ProgramArguments = ["${pkgsFor.crew}/bin/crew" "hosts" "--refresh" "--quiet"];
            EnvironmentVariables.PATH = "${refreshPath}:/usr/sbin:/sbin";
            StandardOutPath = hostMapLog;
            StandardErrorPath = hostMapLog;
            StartInterval = 600;
            RunAtLoad = false;
          };
        };
      })
      (lib.optionalAttrs cfg.refreshHarness.enable {
        dispatcher-refresh-harness = {
          enable = true;
          config = {
            ProgramArguments = ["${pkgsFor.refresh-harness}/bin/refresh-harness"];
            EnvironmentVariables.PATH = refreshPath;
            StandardOutPath = harnessLog;
            StandardErrorPath = harnessLog;
            StartCalendarInterval = [
              {
                Weekday = 1;
                Hour = 0;
                Minute = 0;
              }
            ];
            RunAtLoad = false;
          };
        };
      })
      (lib.optionalAttrs superSvc {
        dispatcher-super = {
          enable = true;
          config = {
            ProgramArguments = superArgv "watch";
            EnvironmentVariables = superDarwinEnv;
            StandardOutPath = superLog;
            StandardErrorPath = superLog;
            StartInterval = 300;
            RunAtLoad = true;
          };
        };
      })
    ]);

    xdg.configFile = lib.optionalAttrs (cfg.userSettings != null) {
      "dispatcher/settings.json".source = config.lib.file.mkOutOfStoreSymlink cfg.userSettings;
    };
  };
}

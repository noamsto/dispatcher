bats_require_minimum_version 1.5.0 # `run --separate-stderr`

# Every test here runs a real `nix build`/`nix eval`/`nix store` against the
# shared local flake -- including one `nix build` of many outputs at once.
# On a cold git-fetcher cache that races inside nix, independent of
# bats-level concurrency. CI runs this file exactly once,
# in the non-matrix job bats-module, alone on that runner. Shards exclude it
# (bats-shard.sh) and do not share that runner's store.
# BATS_NO_PARALLELIZE_WITHIN_FILE stays for any direct/ad-hoc `bats --jobs`
# invocation that includes this file alongside others.
export BATS_NO_PARALLELIZE_WITHIN_FILE=true

# shellcheck source=/dev/null
source "$BATS_TEST_DIRNAME/coverage.bash"

# setup_file runs once per file, before any test in it. Every test below used
# to `nix build`/`nix eval` on its own -- each invocation is a full flake
# evaluation, and the nine-way build alone dominates a worker's edit loop.
# Build and evaluate exactly once here instead, and have every test read the
# results out of $BATS_FILE_TMPDIR (the one directory bats keeps alive for
# the whole file, unlike $BATS_TEST_TMPDIR which is per-test).
setup_file() {
  local root="$BATS_TEST_DIRNAME/.."

  nix build --no-link --print-out-paths \
    "$root#crew" "$root#dispatch" "$root#dispatch-resume" "$root#dispatcher" \
    "$root#refresh-scores" "$root#refresh-budget" "$root#refresh-models" "$root#pr-watch" \
    "$root#reviewer-roster" "$root#permission-check" "$root#crew-dash" "$root#lead-launcher" \
    "$root#overseer" "$root#refresh-harness" \
    >"$BATS_FILE_TMPDIR/out-paths"

  # The module's own eval, through a real `lib.evalModules` (not a bare call
  # of the module function) so option defaults, merging and the mkIf'd config
  # body apply exactly as they would for a real home-manager user. A stub
  # module declares only the handful of home-manager options this module
  # touches (home.*, xdg.configFile, config.lib.file.mkOutOfStoreSymlink) and
  # a stand-in for lib.hm.dag.entryAfter, so evaluating needs no home-manager
  # input. Emitted as one JSON object -- five config shapes plus the option
  # list all fit in one `nix eval`, which is what keeps this to a single
  # invocation.
  cat >"$BATS_FILE_TMPDIR/eval-expr.nix" <<'NIXEOF'
let
  root = @ROOT@;
  self = builtins.getFlake (toString root);
  # Locked flake input, not <nixpkgs>. The channel is a second, unlocked
  # nixpkgs fetch and eval on a cold runner.
  nixpkgs = self.inputs.nixpkgs;
  nixlib = nixpkgs.lib;
  # hm.dag.entryAfter is the only home-manager lib helper the module calls;
  # stub it to the DAG-free shape the module's own comments already treat it
  # as ({ inherit data; }) rather than pull in home-manager as a dependency.
  extLib = nixlib.extend (_: _: {hm.dag.entryAfter = _: data: {inherit data;};});
  pkgs = nixpkgs.legacyPackages.${builtins.currentSystem};
  darwinPkgs = nixpkgs.legacyPackages.aarch64-darwin;

  # Declares just enough of the home-manager option surface for the module
  # to write into for real: home.packages/sessionVariables/file/activation,
  # xdg.configFile, and the config.lib.file.mkOutOfStoreSymlink helper.
  stub = {lib, ...}: {
    options = {
      home.packages = lib.mkOption {
        type = lib.types.listOf lib.types.package;
        default = [];
      };
      home.homeDirectory = lib.mkOption {
        type = lib.types.str;
        default = "/home/test";
      };
      home.username = lib.mkOption {
        type = lib.types.str;
        default = "test";
      };
      home.sessionVariables = lib.mkOption {
        type = lib.types.attrsOf lib.types.str;
        default = {};
      };
      home.file = lib.mkOption {
        type = lib.types.attrsOf lib.types.raw;
        default = {};
      };
      home.activation = lib.mkOption {
        type = lib.types.attrsOf lib.types.raw;
        default = {};
      };
      xdg.configFile = lib.mkOption {
        type = lib.types.attrsOf lib.types.raw;
        default = {};
      };
      systemd.user = lib.mkOption {
        # `services` and `timers` are themselves attr-merging (home-manager
        # declares them attrsOf submodule); model that nesting so a
        # value-level `lib.mkMerge` over the Linux block merges the two
        # units instead of colliding on the shared `services`/`timers` key.
        type = lib.types.attrsOf (lib.types.attrsOf lib.types.raw);
        default = {};
      };
      launchd.agents = lib.mkOption {
        type = lib.types.attrsOf lib.types.raw;
        default = {};
      };
      lib = lib.mkOption {
        type = lib.types.attrsOf lib.types.raw;
        default = {};
      };
      assertions = lib.mkOption {
        type = lib.types.listOf lib.types.raw;
        default = [];
      };
    };
    config.lib.file.mkOutOfStoreSymlink = p: "out-of-store:" + p;
  };

  evalOn = evalPkgs: cfg:
    (extLib.evalModules {
      modules = [
        stub
        self.homeManagerModules.default
        {
          _module.args.pkgs = evalPkgs;
          programs.dispatcher = cfg;
        }
      ];
    }).config;
  eval = evalOn pkgs;

  optionNames = builtins.attrNames
    (extLib.evalModules {
      modules = [
        stub
        self.homeManagerModules.default
        {
          _module.args.pkgs = pkgs;
          programs.dispatcher.enable = false;
        }
      ];
    }).options.programs.dispatcher;

  findPkg = name: pkgList: nixlib.findFirst (p: p.name == name) null pkgList;

  # sessionVariables/fileNames/activationNames/packageNames/xdgConfigFile are
  # forced (not just referenced) so a typo'd option, a bad importJSON path or
  # a broken interpolation fails the eval here, not on a real rebuild.
  mkResult = cfg: let
    r = eval cfg;
  in
    builtins.deepSeq [r.home.sessionVariables r.home.file r.home.activation r.xdg.configFile] {
      sessionVariables = r.home.sessionVariables;
      fileNames = builtins.attrNames r.home.file;
      activationNames = builtins.attrNames r.home.activation;
      packageNames = map (p: p.name) r.home.packages;
      xdgConfigFile = r.xdg.configFile;
      systemdUser = r.systemd.user;
      launchdAgents = r.launchd.agents;
      locked = builtins.fromJSON (builtins.readFile r.programs.dispatcher.lockedSettingsFile);
      claudePluginDir = r.programs.dispatcher.claudePluginDir;
      codexPlugin = builtins.replaceStrings ["\n"] [" "] (r.home.activation.dispatcherCodexPlugin.data or "");
      cursorSkills = builtins.replaceStrings ["\n"] [" "] (r.home.activation.dispatcherCursorSkills.data or "");
      codexPluginRaw = r.home.activation.dispatcherCodexPlugin.data or "";
      cursorSkillsRaw = r.home.activation.dispatcherCursorSkills.data or "";
      dispatchDrv = (findPkg "dispatch" r.home.packages).drvPath;
      # Realisable derivations behind the two derived skill trees.
      skillDrvs = builtins.filter (nixlib.hasSuffix ".drv") (builtins.attrNames (builtins.getContext (r.programs.dispatcher.claudePluginDir + r.home.sessionVariables.DISPATCHER_SKILLS_DIR)));
    };

  mkDrvs = cfg: let
    r = eval cfg;
  in {
    dispatchConfigDrv = (findPkg "dispatch-config" r.home.packages).drvPath;
    dispatchDrv = (findPkg "dispatch" r.home.packages).drvPath;
  };

  fullCfg = {
    enable = true;
    profile = "work";
    engines = ["claude" "codex" "cursor" "pi" "agy"];
    grantRoots = ["/a/git" "/b/src"];
    fleetBudget = 0;
    fleetBackfillAfter = 600;
    fleetHeadTimeout = 300;
    overseer = {
      autoRelaunch = true;
      autoStart = true;
      acceptTrust = true;
      digestEvery = 7200;
      root = "/a/repos";
    };
    superAgent = {
      remoteControl = true;
      homeHost = "houston";
      sessionName = "super phone";
      root = "/a/super";
      mcp = ["claudeai" "sentry"];
    };
    repoTrackers."factify-inc/mono" = "linear:ENG";
    orgTrackers."factify-inc" = "linear:ENG";
    openrouter = {
      monthlyTarget = 50;
      keyFile = "/run/agenix/openrouter";
    };
    anthropic.adminKeyFile = "/run/agenix/anthropic-admin";
    anthropicCredits = {
      balanceUsd = 200;
      expires = "2026-11-17";
      asOf = "2026-10-25T09:00:00Z";
    };
    localModels."lemonade/Qwen3.8-Flash-Next-MTP" = {
      baseUrl = "http://halo:13305/v1";
      contextWindow = 131072;
      maxConcurrent = 1;
      workerNotes = "- Run only targeted bats files.";
    };
    localModels."lemonade/Reasoner" = {
      baseUrl = "http://halo:13305/v1";
      contextWindow = 4096;
      reasoning = true;
      thinkingFormat = "qwen-chat-template";
      maxTokens = 32768;
      input = ["text" "image"];
      effortThinking.low = "off";
      reviewModel = "openrouter/@preset/ds-flash-1017:max";
    };
    # A second id with no workerNotes: its locked entry must come out without
    # the field, not as JSON null (dispatch-config would refuse a null there).
    localModels."lemonade/Plain" = {
      baseUrl = "http://halo:13305/v1";
      contextWindow = 8192;
    };
    laneProfiles."pi/lemonade/*" = {name = "local";};
    laneProfiles.claude = {name = "security";};
    laneProfiles."pi/gemma/*" = {name = "local";notes = "- targeted only";};
    hosts.mini = {
      ssh = "me@mini";
      repos."acme/widget" = "/r/widget";
    };
    hosts.desk = {
      ssh = "me@desk";
      chrome = true;
      peer = true;
    };
    workerDeniedMcpServers = ["my_browser"];
    chrome = true;
    dispatcherMcp = {"factify-inc" = ["claudeai"]; "factify-inc/mono" = ["claudeai" "analytics"];};
    userSettings = "/home/u/cfg/settings.json";
  };

  noAgentBrowserCfg = {
    enable = true;
    agentBrowser.package = null;
  };

  minimalCfg = {enable = true;};
  refreshOffCfg = {
    enable = true;
    refresh.enable = false;
  };

  harnessOffCfg = {
    enable = true;
    refreshHarness.enable = false;
  };

  reapOffCfg = {
    enable = true;
    reap.enable = false;
  };

  hostMapOffCfg = {
    enable = true;
    hostMap.enable = false;
  };

  hostMapSockCfg = {
    enable = true;
    hostMap.sshAuthSock = "%t/ssh-agent";
  };

  # #1304: the mcpServers catalog, and dispatcherMcp naming its entries.
  mcpCfg = {
    enable = true;
    mcpServers.grafana = {
      url = "https://mcp.grafana.example/mcp";
      headers.Authorization = "Bearer \${GRAFANA_TOKEN}";
    };
    mcpServers.plain = {
      url = "https://plain.example/mcp";
      description = "Plain";
    };
    dispatcherMcp."noamsto/toddl" = ["sentry" "posthog" "grafana"];
  };

  cursorlessCfg = {
    enable = true;
    engines = ["claude" "pi"];
    grantRoots = [];
    openrouter = {
      monthlyTarget = null;
      keyFile = null;
    };
  };

  floatCfg = {
    enable = true;
    engines = ["claude" "pi"];
    grantRoots = [];
    openrouter = {
      monthlyTarget = 12.5;
      keyFile = null;
    };
  };

  codexOnlyCfg = {
    enable = true;
    engines = ["codex"];
  };

  svcCfg = {
    enable = true;
    superAgent = {
      root = "/a/super";
      service.enable = true;
    };
  };
  svcCustomCfg = {
    enable = true;
    superAgent = {
      root = "/a/super";
      service = {
        enable = true;
        tmuxSession = "phone-1";
        engine = "pi";
      };
    };
  };
  svcNoRootCfg = {
    enable = true;
    superAgent.service.enable = true;
  };
  svcHomeCfg = {
    enable = true;
    superAgent = {
      root = "/home/test";
      service.enable = true;
    };
  };
  svcOffCfg = {
    enable = true;
    superAgent.root = "/a/super";
  };
  svcAllOffCfg = {
    enable = true;
    superAgent = {
      root = "/a/super";
      service.enable = true;
    };
    refresh.enable = false;
    reap.enable = false;
    hostMap.enable = false;
    refreshHarness.enable = false;
  };
  svcNullTmpCfg = {
    enable = true;
    superAgent = {
      root = "/a/super";
      service = {
        enable = true;
        tmuxTmpdir = null;
      };
    };
  };
  svcDollarCfg = {
    enable = true;
    superAgent = {
      root = "/a/$x/super";
      service.enable = true;
    };
  };
in {
  options = optionNames;
  full = mkResult fullCfg;
  minimal = mkResult minimalCfg // mkDrvs minimalCfg;
  noAgentBrowser = mkResult noAgentBrowserCfg;
  agentBrowserPath = (eval fullCfg).programs.dispatcher.agentBrowser.executablePath;
  cursorless = mkResult cursorlessCfg;
  float = mkResult floatCfg;
  refreshOff = mkResult refreshOffCfg;
  reapOff = mkResult reapOffCfg;
  hostMapOff = mkResult hostMapOffCfg;
  hostMapSock = mkResult hostMapSockCfg;
  harnessOff = mkResult harnessOffCfg;
  # The launchd agent is picked by hostPlatform, so the Darwin eval takes its
  # package set rather than the host's.
  darwin = let
    d = evalOn darwinPkgs {enable = true;};
  in {
    launchdAgents = d.launchd.agents;
    systemdUser = d.systemd.user;
  };
  cleanupOff = mkResult {enable = true; cleanup.auto = false;};
  policyDefaults = mkResult {enable = true; policy.defaults = ["merge-on-green" "follow-ups"];};
  reposSet = mkResult {
    enable = true;
    repos."/home/me/git/widget" = {
      slug = "acme/widget";
      pushUrl = "git@github.com:acme/widget.git";
    };
  };
  # A path key dispatch-config would refuse at runtime trips an HM assertion
  # naming it; a C1 control passes Nix's [:cntrl:] but not jq's.
  badRepoAsserts = map (a: a.message) (builtins.filter (a: !a.assertion) (eval {
    enable = true;
    repos = {
      "relative/widget" = {slug = "acme/widget"; pushUrl = "git@github.com:acme/widget.git";};
      "/r/wid${builtins.fromJSON "\"\\u0085\""}get" = {slug = "acme/widget"; pushUrl = "u";};
      "/r/trailing/" = {slug = "acme/widget"; pushUrl = "u";};
      "/r/../up" = {slug = "acme/widget"; pushUrl = "u";};
      "/r/ok" = {slug = "acme/widget"; pushUrl = "u";};
    };
  }).assertions);
  # The slug and push URL types match dispatch-config's rules; the last entry
  # is the accepted pair.
  repoValuesAccepted = map (r: (builtins.tryEval (builtins.deepSeq (eval {
      enable = true;
      repos."/r/w" = r;
    }).programs.dispatcher.repos
    true)).success) [
    {slug = "widget"; pushUrl = "u";}
    {slug = "acme/widget"; pushUrl = "-u";}
    {slug = "acme/widget"; pushUrl = "u v";}
    {slug = "acme/widget"; pushUrl = "u" + builtins.fromJSON "\"\\u00a0\"";}
    {slug = "acme/widget"; pushUrl = "git@github.com:acme/widget.git";}
  ];
  darwinCleanupOff = (evalOn darwinPkgs {enable = true; cleanup.auto = false;}).launchd.agents;
  darwinReapOff = (evalOn darwinPkgs {enable = true; reap.enable = false;}).launchd.agents;
  darwinHostMapOff = (evalOn darwinPkgs hostMapOffCfg).launchd.agents;
  darwinHostMapSock = (evalOn darwinPkgs hostMapSockCfg).launchd.agents;
  darwinHarnessOff = (evalOn darwinPkgs {enable = true; refreshHarness.enable = false;}).launchd.agents;
  darwinRefreshOff = (evalOn darwinPkgs {enable = true; refresh.enable = false;}).launchd.agents;
  codexOnly = mkResult codexOnlyCfg // mkDrvs codexOnlyCfg;
  # A malformed or openrouter-provider localModels key must trip an HM
  # assertion (its message names the keys), not wait for dispatch-config to
  # refuse it at runtime.
  badLocalModelAsserts = map (a: a.message) (builtins.filter (a: !a.assertion) (eval {
    enable = true;
    localModels = {
      "no-slash" = {baseUrl = "http://h/v1"; contextWindow = 1;};
      "OpenRouter/m" = {baseUrl = "http://h/v1"; contextWindow = 1;};
      "Anthropic/m" = {baseUrl = "http://h/v1"; contextWindow = 1;};
      "ok/model" = {baseUrl = "http://h/v1"; contextWindow = 1;};
    };
  }).assertions);
  # A host name or repo key dispatch-config would refuse at runtime must trip
  # an HM assertion naming it.
  badHostAsserts = map (a: a.message) (builtins.filter (a: !a.assertion) (eval {
    enable = true;
    hosts = {
      "-bad" = {ssh = "me@h"; repos = {"ok/repo" = "/r";};};
      "good" = {ssh = "me@h"; repos = {"no-slash" = "/r"; "acme/widget" = "/r";};};
    };
  }).assertions);
  goodHostAsserts = builtins.filter (a: !a.assertion) (eval fullCfg).assertions;
  mcp = mkResult mcpCfg;
  goodMcpAsserts = builtins.filter (a: !a.assertion) (eval mcpCfg).assertions;
  # A catalog name or header dispatch-config would refuse at runtime trips an
  # HM assertion naming it; a non-https url is a type error.
  badMcpAsserts = map (a: a.message) (builtins.filter (a: !a.assertion) (eval {
    enable = true;
    mcpServers = {
      analytics = {url = "https://a.example/mcp";};
      ok = {
        url = "https://ok.example/mcp";
        headers = {
          Authorization = "Bearer sk-live-abc123";
          X-Org = "\${ORG}";
          X-Key = "!pass show key";
        };
      };
      # A trailing newline dispatch-config refuses as a control character.
      nl = {
        url = "https://nl.example/mcp";
        headers.X-Key = "!pass show key\n";
      };
    };
  }).assertions);
  badMcpUrlRejected =
    !(builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        mcpServers.a = {url = "http://a.example/mcp";};
      }).programs.dispatcher.mcpServers
      true)).success;
  badMcpDescriptionRejected = builtins.length (builtins.filter (x: !x.success) [
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        mcpServers.a = {url = "https://a.example/mcp"; description = "two\nlines";};
      }).programs.dispatcher.mcpServers
      true))
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        mcpServers.a = {url = "https://a.example/mcp"; description = nixlib.strings.replicate 201 "x";};
      }).programs.dispatcher.mcpServers
      true))
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        mcpServers.a = {url = "https://a.example/mcp"; description = "fine";};
      }).programs.dispatcher.mcpServers
      true))
  ]);
  # An ssh value starting with `-` would be read as an ssh option, and a
  # relative or control-character repo path is refused by dispatch-config:
  # the option types refuse them at eval time.
  badHostValuesRejected = builtins.length (builtins.filter (x: !x.success) [
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        hosts.h = {ssh = "-oProxyCommand=y";};
      }).programs.dispatcher.hosts
      true))
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        hosts.h = {ssh = "me@h"; repos = {"a/b" = "relative";};};
      }).programs.dispatcher.hosts
      true))
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        hosts.h = {ssh = "me@h"; repos = {"a/b" = "/r";};};
      }).programs.dispatcher.hosts
      true))
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        hosts.h = {ssh = "me@h"; repos = {"a/b" = "/a\tb";};};
      }).programs.dispatcher.hosts
      true))
  ]);
  # An anthropicCredits grant dispatch-config would drop -- an impossible
  # date, or asOf not before expires -- trips the module's assertion.
  badCreditAsserts = map (c: map (a: a.message) (builtins.filter (a: !a.assertion) (eval {
      enable = true;
      anthropicCredits = {balanceUsd = 50;} // c;
    }).assertions)) [
    {expires = "2026-02-30"; asOf = "2026-01-25";}
    {expires = "2026-13-01"; asOf = "2026-01-25";}
    {expires = "2026-11-17"; asOf = "2026-10-25T24:00Z";}
    {expires = "2026-11-17"; asOf = "2026-11-17";}
    {expires = "2026-11-17T01:00+02:00"; asOf = "2026-11-17T00:00Z";}
    {expires = "2028-02-29"; asOf = "2028-02-28T22:59:59.5-01:00";}
  ];
  goodLocalModelAsserts = builtins.filter (a: !a.assertion) (eval fullCfg).assertions;
  # An `input` list dispatch-config would refuse -- empty, missing "text", or
  # repeating a value -- trips the module's assertion naming the id instead of
  # refusing every dispatch at runtime.
  badLocalModelInputAsserts = map (a: a.message) (builtins.filter (a: !a.assertion) (eval {
    enable = true;
    localModels = {
      "a/empty" = {baseUrl = "http://h/v1"; contextWindow = 1; input = [];};
      "a/imageonly" = {baseUrl = "http://h/v1"; contextWindow = 1; input = ["image"];};
      "a/dup" = {baseUrl = "http://h/v1"; contextWindow = 1; input = ["text" "text"];};
      "a/ok" = {baseUrl = "http://h/v1"; contextWindow = 1; input = ["text" "image"];};
    };
  }).assertions);
  # `engines = []` must be a type error, not a silently-accepted value that
  # bakes `"engines": []` into the locked settings file (dispatch-config dies
  # on that at runtime).
  emptyEnginesRejected =
    !(builtins.tryEval
      (builtins.deepSeq (eval {
          enable = true;
          engines = [];
        })
        .programs
        .dispatcher
        .engines
        true))
    .success;
  # A lane profile name reaches a task header line and a notes filename, so the
  # option type refuses whitespace, `/` and `..` at eval time.
  badLaneProfileNamesRejected = builtins.length (builtins.filter (x: !x.success) [
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        laneProfiles = {"pi/m" = {name = "bad name";};};
      }).programs.dispatcher.laneProfiles
      true))
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        laneProfiles = {"pi/m" = {name = "../evil";};};
      }).programs.dispatcher.laneProfiles
      true))
    (builtins.tryEval (builtins.deepSeq (eval {
        enable = true;
        laneProfiles = {"pi/m" = {name = "ok-1";};};
      }).programs.dispatcher.laneProfiles
      true))
  ]);
  # sessionName is checked byte-wise by strMatching, which admits the C1
  # controls (U+0080-U+009F) that dispatch-config refuses; a relative root is
  # refused too. The last entry is the accepted pair.
  superAgentValuesAccepted = map (cfg: (builtins.tryEval (builtins.deepSeq (eval {
      enable = true;
      superAgent = cfg;
    }).programs.dispatcher.superAgent
    true)).success) [
    {sessionName = "a" + builtins.fromJSON "\"\\u0085\"" + "b";}
    {sessionName = "a" + builtins.fromJSON "\"\\u009f\"" + "b";}
    {root = "relative";}
    {sessionName = "super phone"; root = "/a/super";}
  ];
  # tmuxSession feeds `tmux -t`, so an empty name or one with `:`/`.` is refused.
  svcTmuxValuesAccepted = map (s: (builtins.tryEval (builtins.deepSeq (eval {
      enable = true;
      superAgent.service.tmuxSession = s;
    }).programs.dispatcher.superAgent.service
    true)).success) ["" "a:b" "a.b" "super"];
  svc = mkResult svcCfg;
  svcCustom = mkResult svcCustomCfg;
  svcNoRoot = mkResult svcNoRootCfg;
  svcNoRootAsserts = map (a: a.message) (builtins.filter (a: !a.assertion) (eval svcNoRootCfg).assertions);
  svcHomeAsserts = map (a: a.message) (builtins.filter (a: !a.assertion) (eval svcHomeCfg).assertions);
  svcOff = mkResult svcOffCfg;
  svcAllOff = mkResult svcAllOffCfg;
  svcNullTmp = mkResult svcNullTmpCfg;
  svcDollar = mkResult svcDollarCfg;
  svcGoodAsserts = builtins.filter (a: !a.assertion) (eval svcCfg).assertions;
  darwinSvc = let
    d = evalOn darwinPkgs svcCfg;
  in {
    launchdAgents = d.launchd.agents;
    systemdUser = d.systemd.user;
  };
  darwinSvcOff = (evalOn darwinPkgs svcOffCfg).launchd.agents;
  darwinSvcAllOff = (evalOn darwinPkgs svcAllOffCfg).launchd.agents;
}
NIXEOF
  sed -i "s|@ROOT@|$root|" "$BATS_FILE_TMPDIR/eval-expr.nix"
  nix eval --impure --json --file "$BATS_FILE_TMPDIR/eval-expr.nix" \
    >"$BATS_FILE_TMPDIR/eval-out.json"

  # Build the module's own baked dispatch-config/dispatch for two engine
  # shapes (engines left unset vs. set to ["codex"]) so the integration tests
  # below run the real binaries, not just inspect the eval.
  nix build --no-link --print-out-paths \
    "$(jq -r '.minimal.dispatchConfigDrv' "$BATS_FILE_TMPDIR/eval-out.json")^out" \
    "$(jq -r '.minimal.dispatchDrv' "$BATS_FILE_TMPDIR/eval-out.json")^out" \
    "$(jq -r '.codexOnly.dispatchConfigDrv' "$BATS_FILE_TMPDIR/eval-out.json")^out" \
    "$(jq -r '.codexOnly.dispatchDrv' "$BATS_FILE_TMPDIR/eval-out.json")^out" \
    >"$BATS_FILE_TMPDIR/baked-out-paths"
}

setup() {
  ROOT="$BATS_TEST_DIRNAME/.."
  EVAL="$BATS_FILE_TMPDIR/eval-out.json"
  # `nix build --print-out-paths` prints one line per installable, in the same
  # order they were given on the command line (see setup_file) -- pinning that
  # assumption here since a future nix reordering them would go undetected: a
  # wrong OUT_* mapping still greps/deepSeqs against a real derivation.
  {
    read -r OUT_CREW
    read -r OUT_DISPATCH
    read -r OUT_DISPATCH_RESUME
    read -r OUT_DISPATCHER
    read -r OUT_REFRESH_SCORES
    read -r OUT_REFRESH_BUDGET
    read -r OUT_REFRESH_MODELS
    read -r OUT_PR_WATCH
    read -r OUT_REVIEWER_ROSTER
    read -r OUT_PERMISSION_CHECK
    read -r OUT_CREW_DASH
    read -r OUT_LEAD_LAUNCHER
    read -r OUT_OVERSEER
    read -r OUT_REFRESH_HARNESS
  } <"$BATS_FILE_TMPDIR/out-paths"
  {
    read -r OUT_MINIMAL_DISPATCH_CONFIG
    read -r OUT_MINIMAL_DISPATCH
    read -r OUT_CODEX_DISPATCH_CONFIG
    read -r OUT_CODEX_DISPATCH
  } <"$BATS_FILE_TMPDIR/baked-out-paths"
}

@test "every package builds" {
  # setup_file already ran the build; a failure there fails the whole file
  # before any test runs. This just proves every out path came back.
  for out in "$OUT_CREW" "$OUT_DISPATCH" "$OUT_DISPATCH_RESUME" "$OUT_DISPATCHER" \
    "$OUT_REFRESH_SCORES" "$OUT_REFRESH_BUDGET" "$OUT_REFRESH_MODELS" "$OUT_PR_WATCH" \
    "$OUT_REVIEWER_ROSTER" "$OUT_PERMISSION_CHECK" "$OUT_CREW_DASH" "$OUT_LEAD_LAUNCHER" \
    "$OUT_OVERSEER" "$OUT_REFRESH_HARNESS" \
    "$OUT_MINIMAL_DISPATCH_CONFIG" "$OUT_MINIMAL_DISPATCH" \
    "$OUT_CODEX_DISPATCH_CONFIG" "$OUT_CODEX_DISPATCH"; do
    [ -n "$out" ]
    [ -e "$out" ]
  done
}

@test "the protocol placeholder is substituted in dispatch" {
  run grep -c '@protocolDir@' "$OUT_DISPATCH/bin/dispatch"
  [ "$output" = "0" ]
}

@test "the protocol placeholder is substituted in dispatcher" {
  run grep -c '@protocolDir@' "$OUT_DISPATCHER/bin/dispatcher"
  [ "$output" = "0" ]
}

@test "the protocol placeholder is substituted in dispatch-resume" {
  run grep -c '@protocolDir@' "$OUT_DISPATCH_RESUME/bin/dispatch-resume"
  [ "$output" = "0" ]
}

@test "the substituted protocol dir actually contains the protocols" {
  # A substituted-but-wrong path would leave every dispatched worker unable to
  # find its protocol, and nothing else would notice until a live run.
  dir="$(grep -o '/nix/store/[^"}]*' "$OUT_DISPATCH/bin/dispatch" | grep -i protocol | head -1)"
  [ -n "$dir" ]
  [ -f "$dir/WORKER_PROTOCOL.md" ]
  [ -f "$dir/WORKER_PROTOCOL.claude.md" ]
  [ -f "$dir/DISPATCHER_PROTOCOL.md" ]
  # dispatch --review resolves this one at dispatch time and aborts without it.
  [ -f "$dir/REVIEW_TASK.md" ]
  [ -f "$dir/EVIDENCE_REVIEW.md" ]
}

# keep_row runs one row under set -e and keeps going. finish_rows fails once,
# naming every row that failed. A short read must not pass with zero rows.
begin_rows() {
  ROW_FAILS=()
  ROW_N=0
}

keep_row() {
  local id=$1 err rc
  shift
  local -a cmd=("$@")
  ROW_N=$((ROW_N + 1))
  set +e
  err=$(
    set -e
    trap - ERR
    "${cmd[@]}" 2>&1
  )
  rc=$?
  set -e
  if [ "$rc" -ne 0 ]; then
    ROW_FAILS+=("$id")
    printf 'row %s failed\n' "$id" >&2
    if [ -n "$err" ]; then
      printf '%s\n' "$err" >&2
    fi
    BATS_ERROR_STATUS=
    BATS_ERROR_SUFFIX=
  fi
}

finish_rows() {
  local want=$1
  if [ "$ROW_N" -ne "$want" ]; then
    printf 'expected %s rows, ran %s\n' "$want" "$ROW_N" >&2
    return 1
  fi
  if [ "${#ROW_FAILS[@]}" -gt 0 ]; then
    printf 'failed rows: %s\n' "${ROW_FAILS[*]}" >&2
    return 1
  fi
}

# F56: @skillsDir@, @crossRepoHintLib@ (#398/#420), and @protocolRev@ are
# substituted in dispatch and dispatch-resume. An unsubstituted token is not a
# readable path (pi --skill would drop the harness skills; the lane hint would
# be skipped). Read-only greps of the build outputs; no per-row reset.
@test "placeholders are substituted in dispatch and dispatch-resume" {
  begin_rows
  local row token
  while IFS='|' read -r row token; do
    [ -n "$row" ] || continue
    keep_row "$row" placeholder_two_row "$token"
  done <<'ROWS'
skills|@skillsDir@
cross-repo|@crossRepoHintLib@
protocol-rev|@protocolRev@
ROWS
  finish_rows 3
}

placeholder_two_row() { # token
  run grep -c "$1" "$OUT_DISPATCH/bin/dispatch"
  [ "$output" = "0" ]
  run grep -c "$1" "$OUT_DISPATCH_RESUME/bin/dispatch-resume"
  [ "$output" = "0" ]
}

@test "the substituted skills dir actually contains the harness skills" {
  dir="$(grep -o '/nix/store/[^"}]*' "$OUT_DISPATCH/bin/dispatch" | grep -- '-skills$' | head -1)"
  [ -n "$dir" ]
  [ -f "$dir/spec-plan-critic/SKILL.md" ]
  [ -f "$dir/deslop/SKILL.md" ]
}

@test "the substituted cross-repo hint lib exists and defines the helper" {
  lib="$(grep -o '/nix/store/[^"}]*cross-repo-hint[^"}]*' "$OUT_DISPATCH/bin/dispatch" | head -1)"
  [ -n "$lib" ]
  [ -f "$lib" ]
  grep -q '^cross_repo_hint() {' "$lib"
}

@test "the substituted budget-gate lib exists and defines the quota predicates" {
  local bin
  for bin in "$OUT_DISPATCH/bin/dispatch"; do
    run grep -c '@budgetGateLib@' "$bin"
    [ "$output" = "0" ]
  done
  lib="$(grep -o '/nix/store/[^"}]*budget-gate[^"}]*' "$OUT_DISPATCH/bin/dispatch" | head -1)"
  [ -n "$lib" ]
  [ -f "$lib" ]
  grep -q '^_budget_windows() {' "$lib"
}

# F57: @worktreeGitLib@ (#539), @grantCheckLib@ (#536), @localModelsLib@,
# @openrouterKeyLib@ and @modelResolve@ are substituted in each consumer. An unsubstituted token is not a readable path, so the source
# would abort under set -e. Read-only greps; no per-row reset. A row lists only the
# consumers that source that lib: `crew` left both rows with #821, since the entry
# is the Go binary and sources no shared lib (it left worktree-git earlier, in
# #1004).
@test "shared-lib placeholders are substituted in each consumer" {
  begin_rows
  local row token b1 b2 b3
  while IFS='|' read -r row token b1 b2 b3; do
    [ -n "$row" ] || continue
    keep_row "$row" placeholder_three_row "$token" "$b1" "$b2" "$b3"
  done <<ROWS
worktree-git|@worktreeGitLib@|$OUT_DISPATCH/bin/dispatch|$OUT_DISPATCH_RESUME/bin/dispatch-resume|$OUT_PERMISSION_CHECK/bin/permission-check
grant-check|@grantCheckLib@|$OUT_DISPATCH/bin/dispatch|$OUT_DISPATCH_RESUME/bin/dispatch-resume|$OUT_PERMISSION_CHECK/bin/permission-check
local-models|@localModelsLib@|$OUT_DISPATCH/bin/dispatch|$OUT_DISPATCH_RESUME/bin/dispatch-resume|$OUT_REFRESH_BUDGET/bin/refresh-budget
openrouter-key|@openrouterKeyLib@|$OUT_REFRESH_BUDGET/bin/refresh-budget|$OUT_REFRESH_SCORES/bin/refresh-scores
model-resolve|@modelResolve@|$OUT_DISPATCH/bin/dispatch|$OUT_DISPATCH_RESUME/bin/dispatch-resume
ROWS
  finish_rows 5
}

placeholder_three_row() { # token bin… (empty trailing bins are skipped)
  local bin
  for bin in "${@:2}"; do
    [ -n "$bin" ] || continue
    run grep -c "$1" "$bin"
    [ "$output" = "0" ]
  done
}

# The git-config guard runs in crew-go, so the worktree-git lib each consumer
# sources must name a real, executable binary: an unsubstituted token fails
# every guard call closed (exit 127), blocking every anchored git. `crew` left
# the list with #1004: its `stack` arm was the last bash caller, and the Go port
# builds the same argv in internal/wtgit, so the script sources the lib no more.
@test "the worktree-git lib names an executable crew-go in each consumer" {
  begin_rows
  local row bin
  while IFS='|' read -r row bin; do
    [ -n "$row" ] || continue
    keep_row "$row" worktree_git_lib_crew_go_row "$bin"
  done <<ROWS
dispatch|$OUT_DISPATCH/bin/dispatch
dispatch-resume|$OUT_DISPATCH_RESUME/bin/dispatch-resume
permission-check|$OUT_PERMISSION_CHECK/bin/permission-check
ROWS
  finish_rows 3
}

worktree_git_lib_crew_go_row() { # bin
  local lib go
  lib="$(sed -n 's|^ *wt_git_lib="${WORKTREE_GIT_LIB:-\([^"}]*\)}"$|\1|p' "$1" | head -1)"
  [ -n "$lib" ]
  [ -f "$lib" ]
  run grep -c '@crewGoBin@' "$lib"
  [ "$output" = "0" ]
  go="$(sed -n 's|.*${CREW_GO_BIN:-\([^}]*\)}.*|\1|p' "$lib" | head -1)"
  [ -n "$go" ]
  [ -x "$go" ]
}

# #936: the dirs a launcher strips must be exactly the dirs its preamble
# prepends — anything else leaves a pinned `crew` behind or strips a tool the
# launcher still needs. Comparing against each built launcher's own preamble line
# is what makes adding a runtimeInput without baking it (or the reverse) go red.
@test "the launcher-runtime placeholder is substituted and matches each preamble" {
  local out preamble baked
  for out in "$OUT_DISPATCHER/bin/dispatcher" "$OUT_DISPATCH_RESUME/bin/dispatch-resume" "$OUT_DISPATCH/bin/dispatch" "$OUT_LEAD_LAUNCHER/bin/lead-launcher"; do
    run grep -c '@launcherRuntimePath@' "$out"
    [ "$output" = "0" ]
    preamble="$(sed -n 's|^export PATH="\([^"]*\):\$PATH"$|\1|p' "$out")"
    baked="$(sed -n "s|^_launcher_runtime_path='\(.*\)'$|\1|p" "$out")"
    [ -n "$preamble" ]
    [ -n "$baked" ]
    [ "$baked" = "$preamble" ]
  done
}

# A pinned gh would shadow the profile's newer gh, which reads the oauth_token
# entry the pinned one ignores. gh is a trailing fallback instead: nothing
# ahead of the ambient PATH names a gh store dir, and one still sits behind it.
@test "gh is a trailing PATH fallback in every wrapper that ships it" {
  local out preamble
  for out in "$OUT_PR_WATCH/bin/pr-watch" "$OUT_DISPATCH/bin/dispatch" "$OUT_DISPATCH_RESUME/bin/dispatch-resume"; do
    preamble="$(sed -n 's|^export PATH="\([^"]*\):\$PATH"$|\1|p' "$out")"
    [ -n "$preamble" ]
    [[ "$preamble" != *-gh-* ]]
    grep -qE '^export PATH="\$PATH:/nix/store/[^"]*-gh-[^"/]*/bin"$' "$out"
  done
  # makeWrapper: --prefix lines read PATH='<dir>'$PATH, --suffix lines PATH=$PATH'<dir>'.
  run ! grep -qE "^ *PATH='[^']*-gh-[^']*'[$]PATH" "$OUT_CREW/bin/crew"
  grep -qE "^ *PATH=[$]PATH'/nix/store/[^']*-gh-[^'/]*/bin'$" "$OUT_CREW/bin/crew"
}

# dispatch writes lead-launcher's resolved store path into the lead's launch
# line, so it must be on dispatch's own PATH.
@test "dispatch's preamble carries lead-launcher" {
  local preamble
  preamble="$(sed -n 's|^export PATH="\([^"]*\):\$PATH"$|\1|p' "$OUT_DISPATCH/bin/dispatch")"
  [[ ":$preamble:" == *":$OUT_LEAD_LAUNCHER/bin:"* ]]
}

# The default `local` notes ship as a repo file, baked into dispatch as a store
# directory (#842) — an unsubstituted token is not a readable path, and a store
# path without the file would silently drop the lane's notes.
@test "the lane-profiles placeholder is substituted and carries the local notes" {
  run grep -c '@laneProfilesDir@' "$OUT_DISPATCH/bin/dispatch"
  [ "$output" = "0" ]
  dir="$(grep -o '/nix/store/[^"} ]*-lane-profiles' "$OUT_DISPATCH/bin/dispatch" | head -1)"
  [ -n "$dir" ]
  [ -f "$dir/local.md" ]
}

# The `crew` package names its Go entry directly, with no @crewGoBin@ placeholder,
# and hands it its own path as argv[0] (--inherit-argv0).
@test "the crew package wraps the Go entry and keeps its own argv[0]" {
  run grep -c '@crewGoBin@' "$OUT_CREW/bin/crew"
  [ "$output" = "0" ]
  go_bin="$(grep -o '/nix/store/[^"}[:space:]]*-crew-go/bin/crew-go' "$OUT_CREW/bin/crew" | head -1)"
  [ -n "$go_bin" ]
  [ -x "$go_bin" ]
  grep -q 'exec -a "$0"' "$OUT_CREW/bin/crew"

  # The entry's own contract, through the installed name: help on stdout, an
  # unknown subcommand failing with the list on stderr, and no repo needed.
  run "$OUT_CREW/bin/crew" --help
  [ "$status" -eq 0 ]
  [[ "${lines[0]}" == "crew — file-based coordination bus"* ]]
  run --separate-stderr env -u CREW_ID -u CREW_WORKER_ID \
    HOME="$BATS_TEST_TMPDIR/home" XDG_DATA_HOME="$BATS_TEST_TMPDIR/data" \
    "$OUT_CREW/bin/crew" nosuchcommand
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ "${stderr_lines[0]}" == "crew — file-based coordination bus"* ]]
}

# What matters is not only how the wrapper is written but what the exec'd binary
# sees, since CREW_SELF is derived from argv[0]: a copy of the wrapper named
# otherwise must show up under its own name in the entry's cmdline.
@test "the crew wrapper hands the entry its own argv[0]" {
  cp "$OUT_CREW/bin/crew" "$BATS_TEST_TMPDIR/crew-renamed"
  CREW_ID=c1 "$BATS_TEST_TMPDIR/crew-renamed" watch --crew c1 --timeout 3 --interval 5 \
    >"$BATS_TEST_TMPDIR/watch.out" 2>&1 &
  local pid=$!
  sleep 0.4
  local argv0
  argv0="$(tr '\0' '\n' <"/proc/$pid/cmdline" | head -1)"
  wait "$pid"
  [ "$argv0" = "$BATS_TEST_TMPDIR/crew-renamed" ]
}

@test "the built scripts and the built protocol dir carry the same revision" {
  # The baked @protocolRev@ (guard marker, #184/#193) must equal the runtime
  # hash of the baked default protocol dir: sorted `name:sha256;` entries,
  # sha256 of the concatenation, first 16 hex chars — the rule flake.nix uses
  # to bake it and _check_protocol_rev uses to recompute it. One algorithm,
  # two implementations, pinned here: a protocol edit that drifts them apart
  # (or a checkout that no longer matches the build) fails this test. There is
  # no PROTOCOL_REV file to compare against any more — the guard hashes the
  # directory itself.
  dir="$(grep -o '/nix/store/[^"}]*' "$OUT_DISPATCH/bin/dispatch" | grep -i protocol | head -1)"
  [ -n "$dir" ]
  [ ! -f "$dir/PROTOCOL_REV" ]
  rev_dir="$(
    names=()
    shopt -s dotglob nullglob
    for f in "$dir"/*; do
      [ -f "$f" ] || continue
      names+=("$(basename "$f")")
    done
    shopt -u dotglob nullglob
    if [ ${#names[@]} -gt 0 ]; then
      mapfile -t names < <(printf '%s\n' "${names[@]}" | LC_ALL=C sort)
    fi
    entries=""
    for name in "${names[@]}"; do
      entries+="${name}:$(sha256sum "$dir/$name" | cut -d' ' -f1);"$'\n'
    done
    printf '%s' "$entries" | tr -d '\n' | sha256sum | cut -d' ' -f1 | cut -c1-16
  )"
  [ -n "$rev_dir" ]
  rev_dispatch="$(grep -oE 'stamped_rev="[0-9a-f]{16}"' "$OUT_DISPATCH/bin/dispatch" | head -1 | sed -n 's/stamped_rev="\([0-9a-f]\{16\}\)"/\1/p')"
  rev_resume="$(grep -oE 'stamped_rev="[0-9a-f]{16}"' "$OUT_DISPATCH_RESUME/bin/dispatch-resume" | head -1 | sed -n 's/stamped_rev="\([0-9a-f]\{16\}\)"/\1/p')"
  [ -n "$rev_dispatch" ]
  [ "$rev_dispatch" = "$rev_dir" ]
  [ "$rev_resume" = "$rev_dispatch" ]
}

@test "the runtime and Nix rules agree on an edge-case dir (dotfile, prefix names)" {
  # The two implementations must be byte-identical on more than the current
  # six-file tree: a naive line-sort or a non-dotglob glob silently diverges
  # the day a dotfile or a prefix-named pair lands in the protocol dir, making
  # the built-in default refuse every dispatch with an inexplicable hash
  # mismatch. Pin that here with the three shapes that break naive rules:
  # '.hidden' (glob '*/*' misses dotfiles), 'X'/'X1' (line-sort puts X1 first
  # because '1' < ':'; attrNames puts X first), and an EMPTY dir (a raw
  # `printf '%s\n' "${names[@]}"` with zero elements emits a blank line, so an
  # unsorted mapfile would inject an empty name — guards omitted, it hashes
  # `sha256sum "$dir/"` and diverges from Nix's sha256("")).
  scratch="$BATS_TEST_TMPDIR/edge-protocols"
  mkdir -p "$scratch"
  printf 'a' >"$scratch/.hidden"
  printf 'b' >"$scratch/X"
  printf 'c' >"$scratch/X1"
  printf 'd' >"$scratch/GRID"
  printf 'e' >"$scratch/GRID_PROTOCOL.md"
  empty="$BATS_TEST_TMPDIR/edge-protocols-empty"
  mkdir -p "$empty"

  for d in "$scratch" "$empty"; do
    rev_nix="$(nix eval --impure --raw --expr "
      let
        dir = builtins.toPath \"$d\";
        files = builtins.attrNames (builtins.readDir dir);
      in builtins.substring 0 16 (builtins.hashString \"sha256\"
        (builtins.concatStringsSep \"\" (map
          (n: \"\${n}:\${builtins.hashFile \"sha256\" (dir + \"/\${n}\")};\")
          files)))")"
    [ -n "$rev_nix" ]

    rev_bash="$(
      names=()
      shopt -s dotglob nullglob
      for f in "$d"/*; do
        [ -f "$f" ] || continue
        names+=("$(basename "$f")")
      done
      shopt -u dotglob nullglob
      if [ ${#names[@]} -gt 0 ]; then
        mapfile -t names < <(printf '%s\n' "${names[@]}" | LC_ALL=C sort)
      fi
      entries=""
      for name in "${names[@]}"; do
        entries+="${name}:$(sha256sum "$d/$name" | cut -d' ' -f1);"$'\n'
      done
      printf '%s' "$entries" | tr -d '\n' | sha256sum | cut -d' ' -f1 | cut -c1-16
    )"
    [ -n "$rev_bash" ]
    [ "$rev_nix" = "$rev_bash" ]
  done
}

@test "crew does not retain the protocols as a runtime closure reference" {
  # Unlike dispatch and dispatcher, `crew` must not gain a runtime dependency on
  # the protocol tree — as the Go entry it has no source to read either.
  protocols="$(nix store add-path "$ROOT/adapters/core/protocols")"
  run nix-store -q --requisites "$OUT_CREW"
  [ "$status" -eq 0 ]
  [[ "$output" != *"$protocols"* ]]
}

@test "the module declares its options" {
  run jq -e '(.options | index("enable")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("profile")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("lockedSettingsFile")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("userSettings")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("localModels")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("laneProfiles")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("workerDeniedMcpServers")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("chrome")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("agentBrowser")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("refreshHarness")) != null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the laneProfiles option type rejects a name that is not a profile id" {
  run jq -e '.badLaneProfileNamesRejected == 2' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module rejects an anthropicCredits grant with an impossible date or asOf not before expires" {
  run jq -e '.badCreditAsserts | length == 6 and all(.[0:5][]; length == 1) and .[5] == []' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.badCreditAsserts | (.[0][0] | contains("expires 2026-02-30 is not a real date"))
    and (.[1][0] | contains("expires 2026-13-01 is not a real date"))
    and (.[2][0] | contains("asOf 2026-10-25T24:00Z is not a real date"))
    and (.[3][0] | contains("asOf 2026-11-17 is not before expires 2026-11-17"))
    and (.[4][0] | contains("is not before expires 2026-11-17T01:00+02:00"))
    and (.[0][0] | startswith("programs.dispatcher.anthropicCredits: "))' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module declares an assertion that rejects bad localModels keys" {
  run jq -e '(.badLocalModelAsserts | length) == 1 and (.badLocalModelAsserts[0] | contains("no-slash") and contains("OpenRouter/m") and contains("Anthropic/m") and (contains("ok/model") | not))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.goodLocalModelAsserts == []' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module asserts a localModels input list dispatch-config would refuse" {
  run jq -e '(.badLocalModelInputAsserts | length) == 1 and (.badLocalModelInputAsserts[0] | contains("a/empty") and contains("a/imageonly") and contains("a/dup") and (contains("a/ok") | not))' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module declares assertions that reject bad hosts names and repo keys" {
  run jq -e '(.badHostAsserts | length) == 2 and (.badHostAsserts | map(contains("-bad")) | any) and (.badHostAsserts | map(contains("good.no-slash")) | any) and (.badHostAsserts | map(contains("acme/widget")) | any | not)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.goodHostAsserts == []' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.sessionName with a C1 control or a relative superAgent.root fails the option type" {
  run jq -e '.superAgentValuesAccepted == [false, false, false, true]' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service.tmuxSession rejects an empty name or one with : or ." {
  run jq -e '.svcTmuxValuesAccepted == [false, false, false, true]' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "hosts ssh and repo path values the resolver refuses fail the option type" {
  run jq -e '.badHostValuesRejected == 3' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module declares the engines option" {
  for name in engines grantRoots fleetBudget fleetBackfillAfter fleetHeadTimeout overseer repoTrackers orgTrackers; do
    run jq -e --arg n "$name" '(.options | index($n)) != null' "$EVAL"
    [ "$status" -eq 0 ]
  done
}

@test "engines = [] is rejected by the option type" {
  run jq -e '.emptyEnginesRejected == true' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module declares the openrouter option" {
  run jq -e '(.options | index("openrouter")) != null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module declares the anthropic option" {
  run jq -e '(.options | index("anthropic")) != null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "anthropic.adminKeyFile lands in the locked layer only when set" {
  run jq -e '.full.locked.anthropic == {"adminKeyFile": "/run/agenix/anthropic-admin"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.minimal.locked | has("anthropic") | not' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the module's config body evaluates, and wires the protocol dir for real" {
  # `nix flake check` reports homeManagerModules as UNCHECKED, so an eval error
  # here would otherwise surface only in a consumer's rebuild.
  run jq -e '.full.sessionVariables.DISPATCHER_PROTOCOL_DIR | endswith("/adapters/core/protocols")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.sessionVariables.DISPATCHER_REVIEWERS_DIR | endswith("/adapters/core/reviewers")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.sessionVariables.DISPATCHER_CRITICS_DIR | endswith("/adapters/core/critics")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.noAgentBrowser.sessionVariables.DISPATCHER_SKILLS_DIR | endswith("/adapters/core/skills")' "$EVAL"
  [ "$status" -eq 0 ]
  # Every CLI the module claims to install, resolved from the flake — a package
  # that isn't in `packages` fails the eval outright, not a grep.
  for pkg in crew crew-dash dispatch dispatch-resume dispatcher refresh-scores refresh-budget refresh-models refresh-harness pr-watch reviewer-roster permission-check dispatch-config overseer completions; do
    run jq -e --arg p "$pkg" '(.full.packageNames | index($p)) != null' "$EVAL"
    [ "$status" -eq 0 ]
  done
}

@test "the refresh timer runs both cache refreshes daily on Linux, and nothing on Darwin" {
  run jq -e '.full.systemdUser.timers["dispatcher-refresh"].Timer == {"OnCalendar": "daily", "Persistent": true, "RandomizedDelaySec": "1h"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.timers["dispatcher-refresh"].Install.WantedBy == ["timers.target"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-refresh"].Service.Type == "oneshot"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-refresh"].Unit["X-SwitchMethod"] == "keep-old"' "$EVAL"
  [ "$status" -eq 0 ]
  # refresh-models needs cursor-agent, which lives outside the store.
  run jq -e '.full.systemdUser.services["dispatcher-refresh"].Service.Environment == ["PATH=/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-refresh"].Service.ExecStart | length == 2 and (.[0] | test("^-/nix/store/[^/]+-refresh-models/bin/refresh-models$")) and (.[1] | test("^-/nix/store/[^/]+-refresh-scores/bin/refresh-scores$"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.launchdAgents == {}' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the refresh agent is a launchd job on Darwin, with both commands in one run" {
  run jq -e '.darwin.systemdUser == {}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-refresh"] | .enable == true and .config.RunAtLoad == false and .config.StartCalendarInterval == [{"Hour": 0, "Minute": 0}]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-refresh"].config | .EnvironmentVariables.PATH == "/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin" and .StandardErrorPath == "/home/test/Library/Logs/dispatcher-refresh.log" and .StandardOutPath == .StandardErrorPath' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-refresh"].config.ProgramArguments | length == 3 and .[0] == "/bin/sh" and .[1] == "-c" and (.[2] | test("^/nix/store/[^/]+-refresh-models/bin/refresh-models; /nix/store/[^/]+-refresh-scores/bin/refresh-scores$"))' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "refresh.enable = false schedules neither unit" {
  run jq -e '(.refreshOff.systemdUser.services["dispatcher-refresh"] == null) and (.refreshOff.systemdUser.timers["dispatcher-refresh"] == null) and (.refreshOff.launchdAgents["dispatcher-refresh"] == null) and (.refreshOff.systemdUser.services["dispatcher-reap"] != null) and (.refreshOff.systemdUser.timers["dispatcher-reap"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.darwinRefreshOff["dispatcher-refresh"] == null) and (.darwinRefreshOff["dispatcher-reap"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the reap timer runs a machine-wide reap on Linux, and nothing on Darwin" {
  run jq -e '.full.systemdUser.timers["dispatcher-reap"].Timer == {"OnCalendar": "*:0/10", "Persistent": true, "RandomizedDelaySec": "1min"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.timers["dispatcher-reap"].Install.WantedBy == ["timers.target"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-reap"].Service.Type == "oneshot"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-reap"].Unit["X-SwitchMethod"] == "keep-old"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-reap"].Service.Environment == ["PATH=/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin", "CREW_RATE_AUTOSWEEP=sync"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-reap"].Service.TimeoutStartSec == "1h"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-reap"].Service.ExecStart | length == 2 and (.[0] | test("^-/nix/store/[^/]+-crew/bin/crew reap --fleet --quiet --no-wait$")) and (.[1] | test("^/nix/store/[^/]+-crew/bin/crew cleanup --auto --fleet$"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.cleanupOff.systemdUser.services["dispatcher-reap"].Service.ExecStart | length == 1 and (.[0] | test("^/nix/store/[^/]+-crew/bin/crew reap --fleet --quiet --no-wait$"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.launchdAgents["dispatcher-reap"] == null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the reap agent is a launchd job on Darwin, every ten minutes" {
  run jq -e '.darwin.launchdAgents["dispatcher-reap"] | .enable == true and .config.RunAtLoad == false and .config.StartInterval == 600' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-reap"].config | .StandardErrorPath == "/home/test/Library/Logs/dispatcher-reap.log" and .StandardOutPath == .StandardErrorPath' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-reap"].config.ProgramArguments | length == 3 and .[0] == "/bin/sh" and .[1] == "-c" and (.[2] | test("^/nix/store/[^/]+-crew/bin/crew reap --fleet --quiet --no-wait; /nix/store/[^/]+-crew/bin/crew cleanup --auto --fleet$"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwinCleanupOff["dispatcher-reap"].config.ProgramArguments | length == 3 and (.[2] | test("^/nix/store/[^/]+-crew/bin/crew reap --fleet --quiet --no-wait$"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-reap"].config.EnvironmentVariables.CREW_RATE_AUTOSWEEP == "sync"' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "refreshHarness schedules a weekly timer and a keep-old oneshot service" {
  run jq -e '.full.systemdUser.timers["dispatcher-refresh-harness"].Timer == {"OnCalendar": "weekly", "Persistent": true, "RandomizedDelaySec": "1h"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.timers["dispatcher-refresh-harness"].Install.WantedBy == ["timers.target"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-refresh-harness"].Service.Type == "oneshot"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-refresh-harness"].Unit["X-SwitchMethod"] == "keep-old"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-refresh-harness"].Service.Environment == ["PATH=/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-refresh-harness"].Service.ExecStart | length == 1 and (.[0] | test("^-/nix/store/[^/]+-refresh-harness/bin/refresh-harness$"))' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "refreshHarness runs a Monday-midnight launchd agent on Darwin" {
  run jq -e '.darwin.launchdAgents["dispatcher-refresh-harness"] | .enable == true and .config.RunAtLoad == false and .config.StartCalendarInterval == [{"Hour": 0, "Minute": 0, "Weekday": 1}]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-refresh-harness"].config | .EnvironmentVariables.PATH == "/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin" and .StandardErrorPath == "/home/test/Library/Logs/dispatcher-refresh-harness.log" and .StandardOutPath == .StandardErrorPath' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-refresh-harness"].config.ProgramArguments | length == 1 and (.[0] | test("^/nix/store/[^/]+-refresh-harness/bin/refresh-harness$"))' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "refreshHarness.enable = false schedules neither unit" {
  run jq -e '(.harnessOff.systemdUser.services["dispatcher-refresh-harness"] == null) and (.harnessOff.systemdUser.timers["dispatcher-refresh-harness"] == null) and (.harnessOff.systemdUser.services["dispatcher-refresh"] != null) and (.harnessOff.systemdUser.timers["dispatcher-reap"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.darwinHarnessOff["dispatcher-refresh-harness"] == null) and (.darwinHarnessOff["dispatcher-refresh"] != null) and (.darwinHarnessOff["dispatcher-reap"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "cleanup.auto lands in the locked layer only when set" {
  run jq -e '.cleanupOff.locked.cleanup == {"auto": false}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked | has("cleanup") | not' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "policy.defaults lands in the locked layer only when set" {
  run jq -e '.policyDefaults.locked.policy == {"defaults": ["merge-on-green", "follow-ups"]}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked | has("policy") | not' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "repos lands in the locked layer with push_url, only when set" {
  run jq -e '.reposSet.locked.repos == {"/home/me/git/widget": {"slug": "acme/widget", "push_url": "git@github.com:acme/widget.git"}}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked | has("repos") | not' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "repos asserts a path key dispatch-config would refuse, and its value types match the resolver" {
  run jq -e '(.badRepoAsserts | length) == 1 and (.badRepoAsserts[0] | contains("relative/widget") and contains("/r/wid") and contains("/r/trailing/") and contains("/r/../up") and (contains("/r/ok") | not))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.repoValuesAccepted == [false, false, false, false, true]' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "reap.enable = false schedules neither unit" {
  run jq -e '(.reapOff.systemdUser.services["dispatcher-reap"] == null) and (.reapOff.systemdUser.timers["dispatcher-reap"] == null) and (.reapOff.systemdUser.services["dispatcher-refresh"] != null) and (.reapOff.systemdUser.timers["dispatcher-refresh"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.darwinReapOff["dispatcher-reap"] == null) and (.darwinReapOff["dispatcher-refresh"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service runs ensure at login and a watch timer on Linux" {
  run jq -e '.svc.systemdUser.services["dispatcher-super"] | .Unit["X-SwitchMethod"] == "keep-old" and .Service.Type == "oneshot" and .Service.RemainAfterExit == true and .Service.KillMode == "process" and .Install.WantedBy == ["default.target"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svc.systemdUser.services["dispatcher-super"].Service.Environment == ["PATH=/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin", "TMUX_TMPDIR=%t"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svc.systemdUser.services["dispatcher-super"].Service.ExecStart | test("^/nix/store/[^/]+-dispatcher-super-service ensure --session super --root /a/super --engine claude$")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svc.systemdUser.services["dispatcher-super-watch"] | (.Service.Type == "oneshot" and .Service.KillMode == "process") and (.Service.ExecStart | test("^/nix/store/[^/]+-dispatcher-super-service watch --session super --root /a/super --engine claude$"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svc.systemdUser.services["dispatcher-super-watch"].Unit.After == ["dispatcher-super.service"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svc.systemdUser.services["dispatcher-super-watch"].Service.Environment ==["PATH=/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin", "TMUX_TMPDIR=%t"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svc.systemdUser.timers["dispatcher-super-watch"] | .Timer == {"OnBootSec": "5min", "OnUnitActiveSec": "5min"} and .Install.WantedBy == ["timers.target"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svc.launchdAgents == {}' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service.tmuxTmpdir null leaves only PATH in both Linux units" {
  run jq -e '.svcNullTmp.systemdUser.services["dispatcher-super"].Service.Environment == ["PATH=/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svcNullTmp.systemdUser.services["dispatcher-super-watch"].Service.Environment == ["PATH=/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin"]' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "a literal dollar in superAgent.root is escaped as $$ in the Linux ExecStart" {
  run jq -e '.svcDollar.systemdUser.services["dispatcher-super"].Service.ExecStart | contains("/a/$$x/super") and (contains("/a/$x/super") | not)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svcDollar.systemdUser.services["dispatcher-super-watch"].Service.ExecStart | contains("/a/$$x/super")' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service on Darwin sets no TMUX_TMPDIR by default" {
  run jq -e '.darwinSvc.launchdAgents["dispatcher-super"].config.EnvironmentVariables == {"PATH": "/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin"}' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service.tmuxSession and engine are reflected in the Linux units" {
  run jq -e '.svcCustom.systemdUser.services["dispatcher-super"].Service.ExecStart | test(" ensure --session phone-1 --root /a/super --engine pi$")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svcCustom.systemdUser.services["dispatcher-super-watch"].Service.ExecStart | test(" watch --session phone-1 --root /a/super --engine pi$")' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service without a root, or with the home directory as root, asserts and schedules nothing" {
  run jq -e '(.svcNoRootAsserts | length) == 1 and (.svcNoRootAsserts | map(contains("superAgent.root")) | any)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.svcNoRoot.systemdUser.services["dispatcher-super"] == null) and (.svcNoRoot.systemdUser.timers["dispatcher-super-watch"] == null)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.svcHomeAsserts | length) == 1 and (.svcHomeAsserts | map(contains("superAgent.root")) | any)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.svcGoodAsserts == []' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service.enable = false schedules no super units on Linux or Darwin" {
  run jq -e '(.svcOff.systemdUser.services["dispatcher-super"] == null) and (.svcOff.systemdUser.services["dispatcher-super-watch"] == null) and (.svcOff.systemdUser.timers["dispatcher-super-watch"] == null)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwinSvcOff["dispatcher-super"] == null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the host-map timer refreshes the host map on Linux, and nothing on Darwin" {
  run jq -e '.full.systemdUser.timers["dispatcher-host-map"].Timer == {"OnCalendar": "*:0/10", "Persistent": true, "RandomizedDelaySec": "1min"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.timers["dispatcher-host-map"].Install.WantedBy == ["timers.target"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-host-map"].Service.Type == "oneshot"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-host-map"].Unit["X-SwitchMethod"] == "keep-old"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-host-map"].Service.TimeoutStartSec == "5min"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.systemdUser.services["dispatcher-host-map"].Service.ExecStart | length == 1 and (.[0] | test("^-/nix/store/[^/]+-crew/bin/crew hosts --refresh --quiet$"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.launchdAgents["dispatcher-host-map"] == null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the host-map service sets SSH_AUTH_SOCK on Linux only when hostMap.sshAuthSock is set" {
  run jq -e '.full.systemdUser.services["dispatcher-host-map"].Service.Environment | map(select(startswith("SSH_AUTH_SOCK="))) == []' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.hostMapSock.systemdUser.services["dispatcher-host-map"].Service.Environment | index("SSH_AUTH_SOCK=%t/ssh-agent") != null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the host-map agent is a launchd job on Darwin, every ten minutes, without SSH_AUTH_SOCK" {
  run jq -e '.darwin.launchdAgents["dispatcher-host-map"] | .enable == true and .config.RunAtLoad == false and .config.StartInterval == 600' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-host-map"].config | .StandardErrorPath == "/home/test/Library/Logs/dispatcher-host-map.log" and .StandardOutPath == .StandardErrorPath' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-host-map"].config.ProgramArguments | length == 4 and (.[0] | test("^/nix/store/[^/]+-crew/bin/crew$")) and .[1:] == ["hosts", "--refresh", "--quiet"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-host-map"].config.EnvironmentVariables.PATH | contains("/usr/sbin")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.launchdAgents["dispatcher-host-map"].config.EnvironmentVariables | has("SSH_AUTH_SOCK") | not' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwinHostMapSock["dispatcher-host-map"].config.EnvironmentVariables | has("SSH_AUTH_SOCK") | not' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwin.systemdUser["services"]["dispatcher-host-map"] == null and .darwin.systemdUser["timers"]["dispatcher-host-map"] == null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "hostMap.enable = false schedules neither unit, nor the Darwin agent" {
  run jq -e '(.hostMapOff.systemdUser.services["dispatcher-host-map"] == null) and (.hostMapOff.systemdUser.timers["dispatcher-host-map"] == null) and (.hostMapOff.systemdUser.services["dispatcher-reap"] != null) and (.hostMapOff.systemdUser.timers["dispatcher-reap"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.darwinHostMapOff["dispatcher-host-map"] == null) and (.darwinHostMapOff["dispatcher-reap"] != null)' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service survives refresh, reap and refreshHarness all off" {
  run jq -e '(.svcAllOff.systemdUser.services["dispatcher-super"] != null) and (.svcAllOff.systemdUser.timers["dispatcher-super-watch"] != null) and (.svcAllOff.systemdUser.services["dispatcher-refresh"] == null)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwinSvcAllOff["dispatcher-super"] != null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "superAgent.service is a RunAtLoad launchd agent on Darwin, every 300s, with no systemd units" {
  run jq -e '.darwinSvc.systemdUser == {}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwinSvc.launchdAgents["dispatcher-super"] | .enable == true and .config.RunAtLoad == true and .config.StartInterval == 300' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwinSvc.launchdAgents["dispatcher-super"].config | .EnvironmentVariables.PATH == "/home/test/.local/bin:/home/test/.nix-profile/bin:/etc/profiles/per-user/test/bin:/run/current-system/sw/bin:/usr/bin:/bin" and .StandardErrorPath == "/home/test/Library/Logs/dispatcher-super.log" and .StandardOutPath == .StandardErrorPath' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.darwinSvc.launchdAgents["dispatcher-super"].config.ProgramArguments | length == 8 and (.[0] | test("^/nix/store/[^/]+-dispatcher-super-service$")) and .[1:] == ["watch", "--session", "super", "--root", "/a/super", "--engine", "claude"]' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "1304: mcpServers lands in the locked layer and dispatcherMcp names its entries" {
  run jq -e '.mcp.locked.mcpServers == {"grafana": {"url": "https://mcp.grafana.example/mcp", "headers": {"Authorization": "Bearer ${GRAFANA_TOKEN}"}}, "plain": {"url": "https://plain.example/mcp", "description": "Plain"}}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.mcp.locked.dispatcherMcp == {"noamsto/toddl": ["sentry", "posthog", "grafana"]}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.goodMcpAsserts == [] and (.full.locked | has("mcpServers") | not)' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.badMcpAsserts | length) == 1 and (.badMcpAsserts[0] | contains("analytics, nl.headers.X-Key, ok.headers.Authorization -- "))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.badMcpUrlRejected == true and .badMcpDescriptionRejected == 2' "$EVAL"
  [ "$status" -eq 0 ]
  # The locked file passes dispatch-config.
  jq '.mcp.locked' "$EVAL" >"$BATS_TEST_TMPDIR/locked.json"
  DISPATCH_LOCKED_SETTINGS="$BATS_TEST_TMPDIR/locked.json" run bash "$BATS_TEST_DIRNAME/../adapters/core/dispatch-config.sh"
  [ "$status" -eq 0 ]
  jq -e '.mcpServers | keys == ["elevenlabs", "grafana", "plain", "posthog", "sentry"]' <<<"$output"
}

@test "the locked settings layer carries the routing options, only when set" {
  run jq -e '.full.locked.grantRoots == ["/a/git", "/b/src"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.profile == "work"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.fleetBudget == 0' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.fleetBackfillAfter == 600' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.fleetHeadTimeout == 300' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.overseer == {"autoRelaunch": true, "autoStart": true, "acceptTrust": true, "digestEvery": 7200, "root": "/a/repos"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.superAgent == {"remoteControl": true, "homeHost": "houston", "sessionName": "super phone", "root": "/a/super", "mcp": ["claudeai", "sentry"]}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.minimal.locked | has("superAgent") | not' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.engines == ["claude", "codex", "cursor", "pi", "agy"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.repoTrackers == {"factify-inc/mono": "linear:ENG"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.orgTrackers == {"factify-inc": "linear:ENG"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.openrouter.keyFile == "/run/agenix/openrouter"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.openrouter.monthlyUsd == 50' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.anthropicCredits == {"balance_usd": 200, "expires": "2026-11-17", "as_of": "2026-10-25T09:00:00Z"}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.options | index("anthropicCredits")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.localModels == {"lemonade/Qwen3.8-Flash-Next-MTP": {"baseUrl": "http://halo:13305/v1", "contextWindow": 131072, "maxConcurrent": 1, "tiers": ["trivial", "standard"], "workerNotes": "- Run only targeted bats files."}, "lemonade/Reasoner": {"baseUrl": "http://halo:13305/v1", "contextWindow": 4096, "maxConcurrent": 1, "maxTokens": 32768, "input": ["text", "image"], "tiers": ["trivial", "standard"], "reasoning": true, "thinkingFormat": "qwen-chat-template", "effortThinking": {"low": "off"}, "reviewModel": "openrouter/@preset/ds-flash-1017:max"}, "lemonade/Plain": {"baseUrl": "http://halo:13305/v1", "contextWindow": 8192, "maxConcurrent": 1, "tiers": ["trivial", "standard"]}}' "$EVAL"
  [ "$status" -eq 0 ]
  # `input` set renders into the locked entry; unset leaves the key out entirely
  # (a JSON null there would make dispatch-config refuse the entry).
  run jq -e '.full.locked.localModels."lemonade/Reasoner".input == ["text", "image"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.localModels."lemonade/Plain" | has("input") | not' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.workerDeniedMcpServers == ["my_browser"]' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.dispatcherChrome == true' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.dispatcherMcp == {"factify-inc": ["claudeai"], "factify-inc/mono": ["claudeai", "analytics"]}' "$EVAL"
  [ "$status" -eq 0 ]

  # Lane profiles: set entries land in the locked layer, and a name-only entry
  # carries no `notes` field at all (an emitted null would fail dispatch-config).
  run jq -e '.full.locked.laneProfiles == {"pi/lemonade/*": {"name": "local"}, "pi/gemma/*": {"name": "local", "notes": "- targeted only"}, "claude": {"name": "security"}}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.laneProfiles."pi/lemonade/*" | has("notes") | not' "$EVAL"
  [ "$status" -eq 0 ]

  # Every routing option left unset: the locked layer holds only the two
  # always-emitted keys, so the user settings file (or the base default)
  # governs everything else.
  run jq -e '.minimal.locked == {"grantRoots": [], "profile": "personal"}' "$EVAL"
  [ "$status" -eq 0 ]

  run jq -e '.float.locked.openrouter.monthlyUsd == 12.5' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the hosts option lands in the locked layer, only when set" {
  run jq -e '(.options | index("hosts")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.hosts == {"mini": {"ssh": "me@mini", "repos": {"acme/widget": "/r/widget"}}, "desk": {"ssh": "me@desk", "chrome": true, "peer": true, "repos": {}}}' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.locked.hosts.mini.ssh == "me@mini"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.minimal.locked | has("hosts") | not' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "agent-browser is installed unless agentBrowser.package is null" {
  run jq -e '.full.packageNames | any(startswith("agent-browser"))' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.noAgentBrowser.packageNames | any(startswith("agent-browser")) | not' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.agentBrowserPath == null or (.agentBrowserPath | endswith("chromium") or endswith("Google Chrome for Testing"))' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "agent-browser skill reaches every enabled engine only when the package is set" {
  # claude: derived plugin dir; pi: derived skills dir; both realised for real.
  run jq -e '.full.skillDrvs | length == 2' "$EVAL"
  [ "$status" -eq 0 ]
  # The derived claude dir still carries the shipped plugin and skills.
  claude_dir=$(jq -r .full.claudePluginDir "$EVAL")
  jq -r '.full.skillDrvs[]' "$EVAL" | xargs nix-store --realise >/dev/null
  [ -f "$claude_dir/skills/agent-browser/SKILL.md" ]
  [ -f "$claude_dir/skills/deslop/SKILL.md" ]
  [ -f "$claude_dir/.claude-plugin/plugin.json" ]
  pi_dir=$(jq -r .full.sessionVariables.DISPATCHER_SKILLS_DIR "$EVAL")
  [ -f "$pi_dir/agent-browser/SKILL.md" ]
  [ -f "$pi_dir/spec-plan-critic/SKILL.md" ]
  # codex and cursor: activation links/copies it.
  run jq -e '.full.codexPlugin | contains("agent-browser")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.full.cursorSkills | test("ln -sfn \"/nix/store/[^\"]*-agent-browser-skill/agent-browser\" \"[^\"]*\"")' "$EVAL"
  [ "$status" -eq 0 ]
  # package = null: nothing shipped, static trees, cursor only removes its own link.
  run jq -e '.noAgentBrowser.skillDrvs == []' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.noAgentBrowser.claudePluginDir | endswith("/adapters/claude-code/plugin")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.noAgentBrowser.sessionVariables.DISPATCHER_SKILLS_DIR | endswith("/adapters/core/skills")' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.noAgentBrowser.codexPlugin | contains("agent-browser") | not' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.noAgentBrowser.cursorSkills | (contains("rm -f") and (contains("ln -sfn \"/nix/store/") and contains("-agent-browser-skill/agent-browser\" ") | not))' "$EVAL"
  [ "$status" -eq 0 ]
  # pi: dispatch bakes the same dir it is handed, so _resolve_dir keeps it.
  full_dispatch=$(jq -r .full.dispatchDrv "$EVAL")
  out=$(nix-store --realise "$full_dispatch")
  grep -q "$pi_dir" "$out/bin/dispatch"
  null_dispatch=$(jq -r .noAgentBrowser.dispatchDrv "$EVAL")
  out=$(nix-store --realise "$null_dispatch")
  null_pi=$(jq -r .noAgentBrowser.sessionVariables.DISPATCHER_SKILLS_DIR "$EVAL")
  grep -qF "$null_pi" "$out/bin/dispatch"
  run grep -qF "pi-skills-agent-browser" "$out/bin/dispatch"
  [ "$status" -eq 1 ]
  # An engine left out gets no copy.
  run jq -e '.codexOnly.skillDrvs == []' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the agent-browser SKILL.md has valid frontmatter, and the codex activation installs it" {
  skill="$ROOT/nix/agent-browser-skill/agent-browser/SKILL.md"
  run yq --front-matter=extract -r '.name' "$skill"
  [ "$status" -eq 0 ]
  [ "$output" = agent-browser ]
  run yq --front-matter=extract -r '.description' "$skill"
  [ "$status" -eq 0 ]
  [[ "$output" != *"over any built-in"* ]]
  run grep -q 'npm i\|hidden:' "$skill"
  [ "$status" -eq 1 ]
  # Run the real activation text against a scratch HOME, store-style read-only modes included.
  home="$BATS_TEST_TMPDIR/chome"
  mkdir -p "$home"
  jq -r .full.codexPluginRaw "$EVAL" >"$BATS_TEST_TMPDIR/codex.sh"
  HOME="$home" bash -c 'run() { "$@"; }; set -e; . "$1"' _ "$BATS_TEST_TMPDIR/codex.sh"
  find "$home/.codex/plugins/cache/dispatcher/dispatcher" -path '*/skills/agent-browser/SKILL.md' | grep -q .
}

@test "cursor activation links agent-browser, and removes only its own link when the package is off" {
  home="$BATS_TEST_TMPDIR/home"
  mkdir -p "$home/.cursor/skills"
  ln -s /nix/store/x-agent-browser-skill/agent-browser "$home/.cursor/skills/agent-browser"
  jq -r .noAgentBrowser.cursorSkillsRaw "$EVAL" >"$BATS_TEST_TMPDIR/off.sh"
  HOME="$home" bash -c 'run() { "$@"; }; . "$1"' _ "$BATS_TEST_TMPDIR/off.sh"
  [ ! -e "$home/.cursor/skills/agent-browser" ] && [ ! -L "$home/.cursor/skills/agent-browser" ]
  # A foreign link survives, with the package off and on.
  ln -s /elsewhere/agent-browser "$home/.cursor/skills/agent-browser"
  HOME="$home" bash -c 'run() { "$@"; }; . "$1"' _ "$BATS_TEST_TMPDIR/off.sh"
  [ "$(readlink "$home/.cursor/skills/agent-browser")" = /elsewhere/agent-browser ]
  jq -r .full.cursorSkillsRaw "$EVAL" >"$BATS_TEST_TMPDIR/on.sh"
  HOME="$home" bash -c 'run() { "$@"; }; . "$1"' _ "$BATS_TEST_TMPDIR/on.sh" 2>/dev/null
  [ "$(readlink "$home/.cursor/skills/agent-browser")" = /elsewhere/agent-browser ]
  # Absent, it is linked in.
  rm "$home/.cursor/skills/agent-browser"
  HOME="$home" bash -c 'run() { "$@"; }; . "$1"' _ "$BATS_TEST_TMPDIR/on.sh"
  [[ "$(readlink "$home/.cursor/skills/agent-browser")" == /nix/store/*-agent-browser-skill/agent-browser ]]
}

@test "no settings var is exported any more, only the four directory ones" {
  for cfgname in full minimal cursorless float; do
    run jq -e --arg c "$cfgname" '[.[$c].sessionVariables | keys[] | select(test("^DISPATCH_"))] | length == 0' "$EVAL"
    [ "$status" -eq 0 ]
    for var in DISPATCHER_PROTOCOL_DIR DISPATCHER_REVIEWERS_DIR DISPATCHER_CRITICS_DIR DISPATCHER_SKILLS_DIR; do
      run jq -e --arg c "$cfgname" --arg v "$var" '.[$c].sessionVariables | has($v)' "$EVAL"
      [ "$status" -eq 0 ]
    done
  done
}

@test "userSettings symlinks the settings file out of the store, unset installs no symlink" {
  run jq -e '.full.xdgConfigFile["dispatcher/settings.json"].source == "out-of-store:/home/u/cfg/settings.json"' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '.minimal.xdgConfigFile | has("dispatcher/settings.json") | not' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "engines left unset installs the codex, cursor, and agy artifacts" {
  run jq -e '(.minimal.activationNames | index("dispatcherCodexPlugin")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.minimal.activationNames | index("dispatcherAgyPlugin")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.minimal.activationNames | index("dispatcherCursorSkills")) != null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '[.minimal.fileNames[] | select(startswith(".cursor/"))] | length > 0' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "a roster without cursor installs no cursor artifacts" {
  run jq -e '[.cursorless.fileNames[] | select(startswith(".cursor/"))] | length == 0' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.cursorless.activationNames | index("dispatcherCursorSkills")) == null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "a roster without codex installs no codex plugin activation" {
  run jq -e '(.cursorless.activationNames | index("dispatcherCodexPlugin")) == null' "$EVAL"
  [ "$status" -eq 0 ]
  run jq -e '(.cursorless.activationNames | index("dispatcherAgyPlugin")) == null' "$EVAL"
  [ "$status" -eq 0 ]
}

@test "the codex plugin is copied as a real dir, never symlinked" {
  # Codex loads plugins only from a real directory under ~/.codex/plugins/cache.
  # A symlinked tree reports "installed, enabled" in `codex plugin list` while
  # its skills never reach the model — so cp -rL is load-bearing. Scoped to the
  # codex activation block: the cursor-skills activation below it intentionally
  # uses ln -sfn, since ~/.cursor/skills is a shared namespace it must not
  # claim wholesale (#130).
  run grep -F 'cp -rL' "$ROOT/nix/hm-module.nix"
  [ "$status" -eq 0 ]
  # A renamed/moved activation attribute would make this extraction match
  # zero lines and silently disarm the guard below — assert it isn't empty
  # first, so that failure mode fails loudly instead of passing green.
  codex_block="$(awk '/dispatcherCodexPlugin =/{f=1} f{print; if (/^ *\/\//) exit}' "$ROOT/nix/hm-module.nix")"
  [ -n "$codex_block" ]
  run grep -cE 'mkOutOfStoreSymlink|ln -s' <<<"$codex_block"
  [ "$output" = "0" ]
}

@test "cursor skills are symlinked in, not claimed as a whole directory" {
  # ~/.cursor/skills is a shared namespace with other producers (#130) — a
  # whole-directory `home.file` source there conflicts the moment another
  # module also populates it. Individual skills must be linked in instead.
  run grep -cE '"\.cursor/skills"\s*=\s*\{' "$ROOT/nix/hm-module.nix"
  [ "$output" = "0" ]
  # Scoped to the dispatcherCursorSkills activation block (same extraction
  # style as the codex test above) so this can't pass on an unrelated ln -sfn
  # elsewhere while the actual symlink activation was dropped.
  skills_block="$(awk '/dispatcherCursorSkills =/{f=1} f{print; if (/^ *$/) exit}' "$ROOT/nix/hm-module.nix")"
  [ -n "$skills_block" ]
  run grep -F 'ln -sfn' <<<"$skills_block"
  [ "$status" -eq 0 ]
  run grep -F '.cursor/skills' <<<"$skills_block"
  [ "$status" -eq 0 ]
}

@test "cursor skill links are enumerated from the adapter dir, not hard-coded" {
  run jq -r '.full.cursorSkills' "$EVAL"
  [ "$status" -eq 0 ]
  [[ "$output" == *'/adapters/cursor/skills/spec-plan-critic" "$skills_dir/spec-plan-critic"'* ]]
  [[ "$output" == *'/adapters/cursor/skills/deslop" "$skills_dir/deslop"'* ]]
}

@test "the reviewers placeholder is substituted in reviewer-roster" {
  run grep -c '@reviewersDir@' "$OUT_REVIEWER_ROSTER/bin/reviewer-roster"
  [ "$output" = "0" ]
}

@test "the root placeholders are substituted in permission-check" {
  run grep -cE '@(protocol|skills|reviewers|critics)Dir@' "$OUT_PERMISSION_CHECK/bin/permission-check"
  [ "$output" = "0" ]
}

@test "reviewer-roster carries yq-go and jq in its closure" {
  yq_path="$(grep -o '/nix/store/[^"}]*' "$OUT_REVIEWER_ROSTER/bin/reviewer-roster" | grep 'yq-go' | head -1)"
  [ -n "$yq_path" ]
  jq_path="$(grep -o '/nix/store/[^"}]*' "$OUT_REVIEWER_ROSTER/bin/reviewer-roster" | grep -- '-jq-' | head -1)"
  [ -n "$jq_path" ]
}

@test "reviewer-roster resolves the harness roster with no env override" {
  export GIT_CONFIG_GLOBAL=/dev/null
  repo="$BATS_TEST_TMPDIR/smoke-repo"
  mkdir -p "$repo"
  git -C "$repo" init -q -b main
  git -C "$repo" config user.email test@example.com
  git -C "$repo" config user.name test
  echo seed >"$repo/seed.txt"
  git -C "$repo" add seed.txt
  git -C "$repo" commit -q -m seed

  run env -u DISPATCHER_REVIEWERS_DIR "$OUT_REVIEWER_ROSTER/bin/reviewer-roster" --base HEAD --repo "$repo" --default HEAD
  [ "$status" -eq 0 ]

  want="$(find "$ROOT/adapters/core/reviewers" -maxdepth 1 -name '*.md' | wc -l | tr -d ' ')"
  [ "$(jq '.reviewers | length' <<<"$output")" -eq "$want" ]
  [ "$(jq '[.reviewers[] | select(.source != "harness")] | length' <<<"$output")" -eq 0 ]
}

@test "built consumers bake the settings resolver" {
  for bin in "$OUT_DISPATCH/bin/dispatch" "$OUT_DISPATCH_RESUME/bin/dispatch-resume" \
    "$OUT_DISPATCHER/bin/dispatcher" "$OUT_REFRESH_BUDGET/bin/refresh-budget" \
    "$OUT_PERMISSION_CHECK/bin/permission-check" "$OUT_OVERSEER/bin/overseer"; do
    run grep -c '@dispatchConfig@' "$bin"
    [ "$output" = "0" ]
    run grep -q '/bin/dispatch-config' "$bin"
    [ "$status" -eq 0 ]
  done

  run env -u DISPATCH_CONFIG_BIN -u DISPATCH_ENGINES -u DISPATCH_LOCKED_SETTINGS \
    XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/cfg" "$OUT_DISPATCH/bin/dispatch" --engines
  [ "$status" -eq 0 ]
}

# #606: the crew package carries dispatch-config, so `crew rate` resolves its
# burn table with DISPATCH_CONFIG_BIN unset and nothing on the inherited PATH.
@test "the crew package resolves its burn table with no dispatch-config on PATH" {
  repo="$BATS_TEST_TMPDIR/crew-606-repo"
  mkdir -p "$repo"
  git -C "$repo" init -q -b main
  git -C "$repo" config user.email test@example.com
  git -C "$repo" config user.name test
  echo seed >"$repo/seed.txt"
  git -C "$repo" add seed.txt
  git -C "$repo" commit -q -m seed

  logf="$(git -C "$repo" rev-parse --path-format=absolute --git-common-dir)/crew/events.jsonl"
  mkdir -p "$(dirname "$logf")"
  jq -nc '{ts:1000, crew_id:"c1", kind:"dispatch", branch:"b", engine:"claude", model:"opus", tier:"deep", effort:"high", title:"t"}' >"$logf"
  jq -nc '{ts:601000, crew_id:"c1", from:"worker:b", to:"dispatcher:c1", kind:"status", body:{state:"done"}}' >>"$logf"

  # `crew rate` sweeps the bus of the cwd, so run inside the fixture repo.
  cd "$repo"
  # PATH=/nonexistent so the only resolver available is the one the wrapper's
  # own runtimeInputs put on PATH; -u DISPATCH_CONFIG_BIN so nothing exported
  # can stand in for it. XDG_CONFIG_HOME/HOME are isolated so a host settings
  # file's burnClasses override cannot flip the asserted class (dispatch-config
  # merges ${XDG_CONFIG_HOME:-$HOME/.config}/dispatcher/settings.json).
  run --separate-stderr env -u DISPATCH_CONFIG_BIN -u _BURN_SETTINGS \
    PATH=/nonexistent XDG_DATA_HOME="$BATS_TEST_TMPDIR/data" \
    XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/cfg" HOME="$BATS_TEST_TMPDIR/home" \
    "$OUT_CREW/bin/crew" rate
  [ "$status" -eq 0 ]
  [[ "$stderr" != *"dispatch-config unavailable"* ]]

  # The class is the real one the baked table assigns opus@high, not the
  # null an empty settings resolve would leave behind.
  run jq -s -c 'group_by(.run_id) | map(max_by(.swept_at)) | .[0].cost_class' \
    "$BATS_TEST_TMPDIR/data/crew/ratings.jsonl"
  [ "$status" -eq 0 ]
  [ "$output" = '"premium"' ]
}

# --- Integration: the module's baked dispatch-config/dispatch, run for real ---

@test "a module install with engines left unset resolves the user settings file's engines" {
  mkdir -p "$BATS_TEST_TMPDIR/cfg/dispatcher"
  echo '{"engines": ["cursor"]}' >"$BATS_TEST_TMPDIR/cfg/dispatcher/settings.json"

  run env -u DISPATCH_ENGINES -u DISPATCH_LOCKED_SETTINGS \
    XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/cfg" "$OUT_MINIMAL_DISPATCH_CONFIG/bin/dispatch-config"
  [ "$status" -eq 0 ]
  [ "$(jq -c '.engines' <<<"$output")" = '["cursor"]' ]
}

@test "a module install with engines set wins over the user settings file's engines" {
  mkdir -p "$BATS_TEST_TMPDIR/cfg/dispatcher"
  echo '{"engines": ["cursor"]}' >"$BATS_TEST_TMPDIR/cfg/dispatcher/settings.json"

  run env -u DISPATCH_ENGINES -u DISPATCH_LOCKED_SETTINGS \
    XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/cfg" "$OUT_CODEX_DISPATCH_CONFIG/bin/dispatch-config"
  [ "$status" -eq 0 ]
  [ "$(jq -c '.engines' <<<"$output")" = '["codex"]' ]
}

@test "a baked dispatch-config ignores DISPATCH_LOCKED_SETTINGS, with a stderr notice" {
  echo '{"engines": ["pi"]}' >"$BATS_TEST_TMPDIR/other-locked.json"

  run --separate-stderr env -u DISPATCH_ENGINES XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/cfg" \
    DISPATCH_LOCKED_SETTINGS="$BATS_TEST_TMPDIR/other-locked.json" \
    "$OUT_CODEX_DISPATCH_CONFIG/bin/dispatch-config"
  [ "$status" -eq 0 ]
  [ "$(jq -c '.engines' <<<"$output")" = '["codex"]' ]
  [[ "$stderr" == *"ignoring DISPATCH_LOCKED_SETTINGS"* ]]
}

@test "a module install's dispatch bakes that same install's dispatch-config" {
  run grep -F "$OUT_CODEX_DISPATCH_CONFIG/bin/dispatch-config" "$OUT_CODEX_DISPATCH/bin/dispatch"
  [ "$status" -eq 0 ]
}

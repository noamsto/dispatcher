package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/cleanup"
	"github.com/noamsto/dispatcher/crew/internal/clef"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/fleet"
	"github.com/noamsto/dispatcher/crew/internal/gc"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/overseer"
	"github.com/noamsto/dispatcher/crew/internal/remote"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/sender"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

// overseerProbes are the sender reads for every overseer: row this process
// reads or posts: the real env, panes and ancestry, plus the settings hosts a
// foreign overseer's name is checked against.
func overseerProbes(e env) sender.Probes {
	p := senderProbes(e.proc)
	p.Hosts = e.peerHosts
	return p
}

// overseerProbe is the capture an overseer asks a repo's --host workers
// through, given the repo's checkout dir.
func overseerProbe(e env, run func(context.Context, remote.Call, io.Writer, io.Writer) int) func(dir string) roster.Capture {
	return overseerProbeFor(overseerProbes(e), run)
}

// overseerProbeFor runs only `crew roster --live -- <crew>` on the host, after
// the overseer sender check for that crew. It never goes through remoteRun,
// which checks dispatcher:<crew> and would refuse the overseer session.
func overseerProbeFor(p sender.Probes, run func(context.Context, remote.Call, io.Writer, io.Writer) int) func(dir string) roster.Capture {
	return func(dir string) roster.Capture {
		return func(ctx context.Context, host string, argv []string, stdout, stderr io.Writer) int {
			refuse := func(format string, a ...any) int {
				_, _ = fmt.Fprintf(stderr, "crew: overseer probe: "+format+"\n", a...)
				return exitFailure
			}
			if len(argv) != 5 || !slices.Equal(argv[:4], []string{"crew", "roster", "--live", "--"}) {
				return refuse("only 'crew roster --live -- <crew>' runs on a host")
			}
			if p.Self == nil {
				return refuse("this host's name cannot be read")
			}
			self, err := p.Self()
			if err != nil {
				return refuse("this host's name cannot be read (%v)", err)
			}
			if reason := sender.Check(ctx, "overseer:"+self, argv[4], p); reason != "" {
				return refuse("%s", reason)
			}
			return run(ctx, remote.Call{Host: host, Cwd: dir, Argv: argv}, stdout, stderr)
		}
	}
}

// overseerOptions are the production reads behind the overseer verbs.
func overseerOptions(e env, stderr io.Writer) overseer.Options {
	o := fleet.Options{Tmux: tmux.Exec{}, Git: git.Exec{}, Clock: clock.FromEnv()}
	return overseer.Options{
		Git:         git.Exec{},
		Clock:       clock.FromEnv(),
		Sender:      overseerProbes(e),
		RunHost:     remote.RunHost,
		Status:      statusOptions(o, e, stderr),
		ServedRoot:  servedRoot,
		Tmux:        tmux.Exec{},
		AcceptTrust: acceptTrust,
	}
}

// overseerSettings is the .overseer object of the dispatcher settings.
// acceptTrust stays raw so only a JSON true enables trust, and a malformed
// value never breaks the root the far verbs read.
type overseerSettings struct {
	Root        string          `json:"root"`
	AcceptTrust json.RawMessage `json:"acceptTrust"`
}

// readOverseerSettings runs dispatch-config for the .overseer object.
func readOverseerSettings(ctx context.Context) (overseerSettings, error) {
	bin := remote.ConfigBin()
	out, err := exec.CommandContext(ctx, bin).Output()
	if err != nil {
		return overseerSettings{}, fmt.Errorf("%s: %w", bin, err)
	}
	var s struct {
		Overseer overseerSettings `json:"overseer"`
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return overseerSettings{}, fmt.Errorf("%s: %w", bin, err)
	}
	return s.Overseer, nil
}

// readCleanupSettings runs dispatch-config for the .cleanup object.
func readCleanupSettings(ctx context.Context) (cleanup.Settings, error) {
	bin := remote.ConfigBin()
	out, err := exec.CommandContext(ctx, bin).Output()
	if err != nil {
		return cleanup.Settings{}, fmt.Errorf("%s: %w", bin, err)
	}
	var s struct {
		Cleanup cleanup.Settings `json:"cleanup"`
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return cleanup.Settings{}, fmt.Errorf("%s: %w", bin, err)
	}
	return s.Cleanup, nil
}

// readPolicyDefaults runs dispatch-config for .policy.defaults, the presets the
// owner turned on by default. An absent key is no defaults; an unreadable or
// malformed policy object is an error.
func readPolicyDefaults(ctx context.Context) ([]string, error) {
	bin := remote.ConfigBin()
	out, err := exec.CommandContext(ctx, bin).Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", bin, err)
	}
	var s struct {
		Policy *struct {
			Defaults *[]string `json:"defaults"`
		} `json:"policy"`
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", bin, err)
	}
	if s.Policy == nil || s.Policy.Defaults == nil {
		return []string{}, nil
	}
	return *s.Policy.Defaults, nil
}

// readClefSettings runs dispatch-config for the .clef object. A host with no
// dispatch-config, or a setting it cannot read, gets the defaults: the triage
// check must never fail on its own configuration.
func readClefSettings(ctx context.Context) clef.Settings {
	def := clef.Settings{URL: clef.DefaultURL, Timeout: clef.DefaultTimeout}
	out, err := exec.CommandContext(ctx, remote.ConfigBin()).Output()
	if err != nil {
		return def
	}
	var s struct {
		Clef struct {
			URL            string `json:"url"`
			TimeoutSeconds int    `json:"timeoutSeconds"`
		} `json:"clef"`
	}
	if json.Unmarshal(out, &s) != nil {
		return def
	}
	if s.Clef.URL != "" {
		def.URL = s.Clef.URL
	}
	if s.Clef.TimeoutSeconds > 0 {
		def.Timeout = time.Duration(s.Clef.TimeoutSeconds) * time.Second
	}
	return def
}

// maxGcDays bounds crewGc's day counts, as dispatch-config does.
const maxGcDays = 36500

// readGcSettings runs dispatch-config for the .crewGc object. A field an older
// config binary does not print takes its default.
func readGcSettings(ctx context.Context) (gc.Settings, error) {
	bin := remote.ConfigBin()
	out, err := exec.CommandContext(ctx, bin).Output()
	if err != nil {
		return gc.Settings{}, fmt.Errorf("%s: %w", bin, err)
	}
	var s struct {
		CrewGc struct {
			GraceDays *int `json:"graceDays"`
			PruneDays *int `json:"pruneDays"`
		} `json:"crewGc"`
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return gc.Settings{}, fmt.Errorf("%s: %w", bin, err)
	}
	g := gc.Settings{GraceDays: 7}
	if s.CrewGc.GraceDays != nil {
		g.GraceDays = *s.CrewGc.GraceDays
	}
	if s.CrewGc.PruneDays != nil {
		g.PruneDays = *s.CrewGc.PruneDays
	}
	if g.GraceDays <= 0 || g.PruneDays < 0 || g.GraceDays > maxGcDays || g.PruneDays > maxGcDays {
		return gc.Settings{}, fmt.Errorf("crewGc: graceDays must be 1..%d and pruneDays 0..%d (got %d, %d)", maxGcDays, maxGcDays, g.GraceDays, g.PruneDays)
	}
	return g, nil
}

// servedRoot is the sweep root the far verbs walk besides the registry:
// .overseer.root of the dispatcher settings, "" when unset. Unreadable
// settings are an error, so a far verb never serves fewer buses than it has.
func servedRoot(ctx context.Context) (string, error) {
	s, err := readOverseerSettings(ctx)
	return s.Root, err
}

// acceptTrust is whether .overseer.acceptTrust is exactly true.
func acceptTrust(ctx context.Context) (bool, error) {
	s, err := readOverseerSettings(ctx)
	return string(s.AcceptTrust) == "true", err
}

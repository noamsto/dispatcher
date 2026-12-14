// Package capability is the one registry of what each supervised engine is
// and how policy must treat it. It is a leaf (standard library only) so both
// sup and policy can read it.
package capability

import (
	"regexp"
	"slices"
	"sort"
)

// ToolKind classifies an engine tool for the baseline policy.
type ToolKind int

const (
	ToolUnknown ToolKind = iota
	ToolRead
	ToolWrite
	ToolBash
	ToolWeb
	ToolMCP
	// ToolSession is chosen by tool name alone; decide inspects no input for it.
	// Only a tool with no effect beyond what the engine's bash baseline already allows may be
	// classified here: pi's todo, and pi's subagent, whose pi -p child pi bash could start itself.
	ToolSession
)

// SessionIDSource says who mints an engine's session id.
type SessionIDSource int

const (
	// PreMinted: the supervisor generates the id and passes it to the engine.
	PreMinted SessionIDSource = iota
	// ServerMinted: the engine reports its own id after session start.
	ServerMinted
)

// CancelMode is how a running turn is cancelled.
type CancelMode int

const (
	CancelInterrupt CancelMode = iota
)

// AskResult is the shape of an engine's answer to an ask.
type AskResult int

const (
	AskQuotedPairs AskResult = iota
	AskPlain
)

// Spelling is how an engine spells a path, which decides the forms policy
// resolves.
type Spelling int

const (
	// SpellHome: the raw path and its ~-expanded trimmed form.
	SpellHome Spelling = iota
	SpellPi
)

// ReadBaseline is what a read outside policy's own checks falls back to.
type ReadBaseline int

const (
	// ReadRoots: allow inside the granted roots, escalate elsewhere.
	ReadRoots ReadBaseline = iota
	ReadAnywhere
)

// BashBaseline is how a bash request is judged.
type BashBaseline int

const (
	// BashGrammar: allow what the read grammar and path checks accept.
	BashGrammar BashBaseline = iota
	// BashLexical: a lexical screen, then allow.
	BashLexical
)

// SessionGrants is how an allow_session verdict is applied.
type SessionGrants int

const (
	// GrantsOnce: allow_session applies to the one request.
	GrantsOnce SessionGrants = iota
	// GrantsEngine: the engine keeps its own session rules.
	GrantsEngine
	// GrantsWriteDirs: a write grant is scoped to the targets' parent dirs.
	GrantsWriteDirs
)

// Policy is the per-engine behaviour policy reads. Tools is what fails
// closed: an entry with nil Tools escalates every request.
type Policy struct {
	Tools map[string]ToolKind
	// FileTools maps a file tool to whether a missing path defaults to Work.
	FileTools map[string]bool
	PathKeys  []string
	// GuardTools maps an engine tool to the claude tool name the guards judge.
	GuardTools map[string]string
	// GrepOutputMode: grep input carries output_mode. False means the guard
	// sees "content", the stricter view.
	GrepOutputMode bool
	Spelling       Spelling
	// ReasonTypes: requests carry decision_reason_type; an unknown one
	// escalates.
	ReasonTypes   bool
	ReadBaseline  ReadBaseline
	BashBaseline  BashBaseline
	MCPAllow      bool
	SessionGrants SessionGrants
}

// Engine is one supervised engine's lifecycle and policy facts.
type Engine struct {
	Name            string
	SessionIDSource SessionIDSource
	SupportsSteer   bool
	CancelMode      CancelMode
	BashTool        string
	ProtectedDirs   []string
	Takeover        bool
	Gate            bool
	AskResult       AskResult
	// Refused: non-empty means the engine is registered but `crew sup run`
	// refuses it, with this reason.
	Refused string
	Policy  Policy
}

const (
	PreMintedPattern    = `^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`
	ServerMintedPattern = `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`
)

var (
	preMintedRe    = regexp.MustCompile(PreMintedPattern)
	serverMintedRe = regexp.MustCompile(ServerMintedPattern)
)

// ValidSessionID reports whether id has the shape this engine's sessions use.
func (e Engine) ValidSessionID(id string) bool {
	switch e.SessionIDSource {
	case ServerMinted:
		return serverMintedRe.MatchString(id)
	case PreMinted:
		return preMintedRe.MatchString(id)
	}
	return false
}

// SessionIDShape names the id shape for messages.
func (e Engine) SessionIDShape() string {
	switch e.SessionIDSource {
	case ServerMinted:
		return "a session id"
	case PreMinted:
		return "a UUID"
	}
	return "a UUID"
}

var registry = map[string]Engine{
	"agy": {
		Name:            "agy",
		SessionIDSource: ServerMinted,
		SupportsSteer:   false,
		CancelMode:      CancelInterrupt,
		BashTool:        "run_command",
		ProtectedDirs:   []string{".gemini"},
		Takeover:        false,
		Gate:            false,
		AskResult:       AskPlain,
		Refused:         "agy acp cannot gate file edits (V6 saw a write outside the session cwd without a permission request)",
		Policy: Policy{
			Tools: map[string]ToolKind{
				"run_command": ToolBash,
				"write_file":  ToolWrite, "edit_file": ToolWrite,
				"read_file": ToolRead,
			},
			FileTools:      map[string]bool{"write_file": false, "edit_file": false, "read_file": false},
			PathKeys:       []string{"Path", "path"},
			GuardTools:     map[string]string{"run_command": "Bash", "read_file": "Read"},
			GrepOutputMode: false,
			Spelling:       SpellHome,
			ReasonTypes:    false,
			ReadBaseline:   ReadRoots,
			BashBaseline:   BashGrammar,
			MCPAllow:       false,
			SessionGrants:  GrantsOnce,
		},
	},
	"claude": {
		Name:            "claude",
		SessionIDSource: PreMinted,
		SupportsSteer:   true,
		CancelMode:      CancelInterrupt,
		BashTool:        "Bash",
		ProtectedDirs:   []string{".claude"},
		Takeover:        true,
		Gate:            false,
		AskResult:       AskQuotedPairs,
		Policy: Policy{
			Tools: map[string]ToolKind{
				"Write": ToolWrite, "Edit": ToolWrite, "MultiEdit": ToolWrite, "NotebookEdit": ToolWrite,
				"Read": ToolRead, "Grep": ToolRead, "Glob": ToolRead,
				"Bash":     ToolBash,
				"WebFetch": ToolWeb, "WebSearch": ToolWeb,
			},
			FileTools: map[string]bool{
				"Read": false, "Write": false, "Edit": false, "MultiEdit": false, "NotebookEdit": false,
				"Grep": true, "Glob": true,
			},
			PathKeys:       []string{"file_path", "notebook_path", "path"},
			GuardTools:     map[string]string{"Bash": "Bash", "Read": "Read", "Grep": "Grep", "Glob": "Glob"},
			GrepOutputMode: true,
			Spelling:       SpellHome,
			ReasonTypes:    true,
			ReadBaseline:   ReadRoots,
			BashBaseline:   BashGrammar,
			MCPAllow:       false,
			SessionGrants:  GrantsEngine,
		},
	},
	"grok": {
		Name:            "grok",
		SessionIDSource: ServerMinted,
		SupportsSteer:   false,
		CancelMode:      CancelInterrupt,
		BashTool:        "run_terminal_command",
		ProtectedDirs:   []string{".grok"},
		Takeover:        false,
		Gate:            false,
		AskResult:       AskPlain,
		Refused:         "grok runs reads anywhere and calls covered by imported Claude allow rules without asking, so crew policy and the secret-read guard never see them",
		Policy: Policy{
			Tools: map[string]ToolKind{
				"run_terminal_command": ToolBash,
				"write":                ToolWrite, "search_replace": ToolWrite, "Delete": ToolWrite,
				"read_file": ToolRead, "list_dir": ToolRead, "glob": ToolRead, "grep": ToolRead,
				"fs/read_text_file": ToolRead,
			},
			FileTools: map[string]bool{
				"read_file": false, "write": false, "search_replace": false, "Delete": false, "fs/read_text_file": false,
				"list_dir": true, "glob": true, "grep": true,
			},
			PathKeys: []string{"file_path", "path", "target_file", "target_directory"},
			GuardTools: map[string]string{
				"run_terminal_command": "Bash",
				"read_file":            "Read", "list_dir": "Read", "fs/read_text_file": "Read",
				"grep": "Grep", "glob": "Glob",
			},
			GrepOutputMode: false,
			Spelling:       SpellHome,
			ReasonTypes:    false,
			ReadBaseline:   ReadRoots,
			BashBaseline:   BashGrammar,
			MCPAllow:       false,
			SessionGrants:  GrantsOnce,
		},
	},
	"pi": {
		Name:            "pi",
		SessionIDSource: PreMinted,
		SupportsSteer:   true,
		CancelMode:      CancelInterrupt,
		BashTool:        "bash",
		ProtectedDirs:   []string{".pi"},
		Takeover:        true,
		Gate:            true,
		AskResult:       AskPlain,
		Policy: Policy{
			Tools: map[string]ToolKind{
				"write": ToolWrite, "edit": ToolWrite,
				"read": ToolRead, "ls": ToolRead, "grep": ToolRead, "find": ToolRead,
				"bash":          ToolBash,
				"fetch_content": ToolWeb, "web_search": ToolWeb,
				"todo": ToolSession, "subagent": ToolSession,
			},
			FileTools: map[string]bool{
				"read": true, "write": false, "edit": false, "ls": true, "grep": true, "find": true,
			},
			PathKeys:       []string{"path"},
			GuardTools:     map[string]string{"bash": "Bash", "read": "Read", "ls": "Read", "find": "Read", "grep": "Grep"},
			GrepOutputMode: false,
			Spelling:       SpellPi,
			ReasonTypes:    false,
			ReadBaseline:   ReadAnywhere,
			BashBaseline:   BashLexical,
			MCPAllow:       true,
			SessionGrants:  GrantsWriteDirs,
		},
	},
}

// Lookup returns the registered engine called name.
func Lookup(name string) (Engine, bool) {
	e, ok := registry[name]
	return e, ok
}

// Names returns the registered engine names, sorted, in a fresh slice.
func Names() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Startable returns the names of the registered engines `crew sup run` will
// start (none of them Refused), sorted, in a fresh slice.
func Startable() []string {
	names := make([]string, 0, len(registry))
	for n, e := range registry {
		if e.Refused == "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// A supervised worker must not plant another engine's hooks or config, even
// for engines with no registry entry.
var unregisteredConfig = []string{".cursor"}

// WorktreeProtected returns the worktree-relative names a supervised worker
// may not write, sorted and deduplicated.
func WorktreeProtected() []string {
	out := []string{".git", ".mcp.json", ".agents"}
	out = append(out, unregisteredConfig...)
	for _, e := range registry {
		out = append(out, e.ProtectedDirs...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

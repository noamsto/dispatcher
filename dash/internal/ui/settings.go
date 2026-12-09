package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/noamsto/dispatcher/dash/internal/data"
	"github.com/noamsto/dispatcher/dash/internal/engines"
	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

type knobKind int

const (
	knobInt knobKind = iota
	knobNumber
	knobBool
	knobEnum
	knobString
)

func (k knobKind) String() string {
	return [...]string{"int", "number", "bool", "enum", "string"}[k]
}

// jsonType is the JSON type a value of this kind must have.
func (k knobKind) jsonType() string {
	switch k {
	case knobBool:
		return "bool"
	case knobEnum, knobString:
		return "string"
	}
	return "number"
}

// knob is one quick setting. A "*" path segment expands to one row per engine
// present in the settings rows.
type knob struct {
	path    []string
	kind    knobKind
	min     float64
	choices []string
	def     string // enum value dispatch assumes when unset
	section string // sidebar group; a section's knobs are contiguous in quickKnobs
	help    string // one line shown under the row
}

func kpath(s ...string) []string { return s }

var (
	efforts = []string{"low", "medium", "high", "xhigh", "max"}
	agents  = engines.Labels()
)

// quickKnobs is the whole Settings tab; adding a knob is one line. Sections
// appear in the sidebar in first-appearance order.
var quickKnobs = []knob{
	{path: kpath("dispatcherAgent"), kind: knobEnum, choices: agents, def: "claude", section: "Engines", help: "Engine the dispatcher session itself runs on"},
	{path: kpath("enabledEngines", "*"), kind: knobBool, section: "Engines", help: "Whether workers may be launched on this engine"},
	{path: kpath("fleetBudget"), kind: knobInt, min: 1, section: "Budget", help: "Most workers the fleet runs at once"},
	{path: kpath("openrouter", "monthlyUsd"), kind: knobNumber, min: 0, section: "Budget", help: "Monthly OpenRouter spend cap in USD"},
	{path: kpath("gemini", "monthlyUsd"), kind: knobNumber, min: 0, section: "Budget", help: "Monthly Gemini spend cap in USD"},
	{path: kpath("orchestratorDefaults", "*", "model"), kind: knobString, section: "Models", help: "Model the orchestrator launches on this engine"},
	{path: kpath("orchestratorDefaults", "*", "effort"), kind: knobEnum, choices: efforts, section: "Models", help: "Reasoning effort the orchestrator requests"},
	{path: kpath("dashTailscale"), kind: knobBool, section: "Dash", help: "Serve the dashboard over the tailnet"},
	{path: kpath("dashAutoOpen"), kind: knobBool, section: "Dash", help: "Open the dashboard when a session starts"},
	{path: kpath("dashPlacement"), kind: knobEnum, choices: []string{"side", "float"}, def: "side", section: "Dash", help: "Where the dashboard pane opens"},
	{path: kpath("rosterDiagram", "autoOpen"), kind: knobBool, section: "Dash", help: "Open the roster diagram automatically"},
	{path: kpath("overseer", "autoRelaunch"), kind: knobBool, section: "Notifications", help: "Relaunch the overseer when it exits"},
	{path: kpath("overseer", "autoStart"), kind: knobBool, section: "Notifications", help: "Start the overseer with the dispatcher"},
	{path: kpath("overseer", "acceptTrust"), kind: knobBool, section: "Notifications", help: "Accept the trust prompt for the overseer"},
	{path: kpath("profile"), kind: knobEnum, choices: []string{"personal", "work"}, def: "personal", section: "General", help: "Settings profile this host runs under"},
	{path: kpath("freshSeams"), kind: knobBool, section: "General", help: "Start each seam in a fresh session"},
	{path: kpath("dispatcherChrome"), kind: knobBool, section: "General", help: "Show the dispatcher chrome in its window"},
}

// knobRow is a knob expanded to one concrete path with its resolved row.
type knobRow struct {
	knob knob
	row  data.SettingRow
}

func dotPath(path []string) string { return strings.Join(path, ".") }

// displayName is the row's dotted path with the engine segment (the knob's
// "*") led by its harness icon; the stored path is unchanged.
func (r knobRow) displayName() string {
	path := slices.Clone(r.row.Path)
	if i := slices.Index(r.knob.path, "*"); i >= 0 && i < len(path) {
		for j := range path {
			if j != i {
				path[j] = cleanText(path[j])
			}
		}
		path[i] = engineLabel(path[i])
		return dotPath(path)
	}
	return cleanText(dotPath(path))
}

// expandKnob returns the concrete paths of k: itself, or one per row whose
// path matches the pattern around its "*" segment, in row order.
func expandKnob(k knob, rows []data.SettingRow) [][]string {
	if !slices.Contains(k.path, "*") {
		return [][]string{k.path}
	}
	var out [][]string
	for _, r := range rows {
		if len(r.Path) != len(k.path) {
			continue
		}
		match := true
		for i, seg := range k.path {
			if seg != "*" && seg != r.Path[i] {
				match = false
				break
			}
		}
		if match {
			out = append(out, r.Path)
		}
	}
	return out
}

// resolveKnob finds path's exact row, else the nearest ancestor row (a leaf
// at a prefix, so the knob's value is unset under it), else a base default.
func resolveKnob(path []string, rows []data.SettingRow) data.SettingRow {
	var anc *data.SettingRow
	for i := range rows {
		r := &rows[i]
		if slices.Equal(r.Path, path) {
			return *r
		}
		if len(r.Path) < len(path) && slices.Equal(r.Path, path[:len(r.Path)]) && (anc == nil || len(r.Path) > len(anc.Path)) {
			anc = r
		}
	}
	if anc != nil {
		return data.SettingRow{Path: path, Origin: anc.Origin, Editable: anc.Editable, LockedOnly: anc.LockedOnly}
	}
	return data.SettingRow{Path: path, Origin: "base", Editable: true}
}

func resolveKnobs(rows []data.SettingRow) []knobRow {
	var out []knobRow
	for _, k := range quickKnobs {
		for _, path := range expandKnob(k, rows) {
			out = append(out, knobRow{knob: k, row: resolveKnob(path, rows)})
		}
	}
	return out
}

func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

func isNull(raw json.RawMessage) bool {
	s := bytes.TrimSpace(raw)
	return len(s) == 0 || string(s) == "null"
}

// jsonTypeOf names the JSON type of raw: null, bool, string, number, array
// or object.
func jsonTypeOf(raw json.RawMessage) string {
	s := bytes.TrimSpace(raw)
	if len(s) == 0 {
		return "null"
	}
	switch s[0] {
	case '"':
		return "string"
	case 't', 'f':
		return "bool"
	case '[':
		return "array"
	case '{':
		return "object"
	case 'n':
		return "null"
	}
	return "number"
}

// displayValue is a row value as shown: unset, an unquoted string, or compact
// JSON.
func displayValue(raw json.RawMessage) string {
	if isNull(raw) {
		return "unset"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return cleanText(s)
	}
	return cleanText(compactJSON(raw))
}

// settingsDeps are the seams the Settings tab needs for writes and editors.
type settingsDeps struct {
	ctx     context.Context
	runner  data.Runner
	bin     string // dispatch-config
	getenv  func(string) string
	exec    func(*exec.Cmd, tea.ExecCallback) tea.Cmd
	tempDir string
}

// requestSettingsMsg asks the root to reload the settings source.
type requestSettingsMsg struct{}

func requestSettings() tea.Msg { return requestSettingsMsg{} }

// settingsWriteMsg is the outcome of a write (or an editor's re-check). path
// is nil for the editor's.
type settingsWriteMsg struct {
	text    string
	err     bool
	path    []string
	value   json.RawMessage
	removed bool
}

// editorDoneMsg arrives when the editor exits; effective marks the read-only
// copy of the merged document, whose temp file tmp is then removed.
type editorDoneMsg struct {
	effective bool
	tmp       string
	err       error
}

// effectiveReadyMsg carries the temp file holding the merged document.
type effectiveReadyMsg struct{ path string }

type settingsView struct {
	deps settingsDeps

	layers   *data.Layers
	warnings []string
	err      *string

	section vm.SettingsView
	loaded  bool
	rows    []knobRow
	cursor  int

	input   textinput.Model
	editing bool
	busy    bool

	// size is the body size of the last View, shared by every copy of the
	// view, so mouse hit-testing sees the layout that was drawn.
	size *ovSize
}

func newSettingsView(sv vm.SettingsView, deps settingsDeps) settingsView {
	v := settingsView{deps: deps, input: textinput.New(), size: &ovSize{}}
	v.input.Prompt = ""
	v.input.CharLimit = 128
	v.load(sv)
	return v
}

// load rebuilds the rows only when the settings section changed: every source
// landing is broadcast to every view, and an unrelated roster refresh must
// not move the cursor or close an open input.
func (v *settingsView) load(sec vm.SettingsView) {
	v.loaded = sec.Loaded
	sec.Loaded = v.section.Loaded // the loaded flag alone is no reason to rebuild
	if v.rows != nil && reflect.DeepEqual(sec, v.section) {
		return
	}
	prev := ""
	if r, ok := v.cur(); ok {
		prev = dotPath(r.row.Path)
	}
	v.section = sec
	v.layers = sec.Layers
	v.warnings = sec.Warnings
	v.err = sec.Error
	v.rows = resolveKnobs(sec.Rows)
	v.cursor = clamp(v.cursor, 0, len(v.rows)-1)
	for i, r := range v.rows {
		if prev != "" && dotPath(r.row.Path) == prev {
			v.cursor = i
		}
	}
}

func (v settingsView) cur() (knobRow, bool) {
	if v.cursor < 0 || v.cursor >= len(v.rows) {
		return knobRow{}, false
	}
	return v.rows[v.cursor], true
}

func (v settingsView) Update(msg tea.Msg) (view, tea.Cmd) {
	switch msg := msg.(type) {
	case snapshotMsg:
		v.load(msg.settings)
		return v, nil

	case settingsWriteMsg:
		v.busy = false
		if !msg.err && msg.path != nil && !msg.removed {
			v.patch(msg.path, msg.value)
		}
		return v, tea.Batch(statusCmd(msg.text, msg.err), requestSettings)

	case editorDoneMsg:
		return v.editorDone(msg)

	case effectiveReadyMsg:
		return v, v.deps.exec(viewerCmd(v.deps.getenv, msg.path), func(err error) tea.Msg {
			return editorDoneMsg{effective: true, tmp: msg.path, err: err}
		})

	case tea.MouseMsg:
		return v.handleMouse(msg)

	case tea.KeyMsg:
		if v.editing {
			return v.handleInput(msg)
		}
		return v.handleKey(msg)
	}
	return v, nil
}

func (v settingsView) enter(data.Selection) (view, tea.Cmd) {
	return v, tea.EnableMouseCellMotion
}

func (v settingsView) leave() (view, tea.Cmd) {
	return v, tea.DisableMouse
}

// patch shows a written value at once, before the reload lands. The rows are
// copied so a copy of the view elsewhere keeps its own.
func (v *settingsView) patch(path []string, value json.RawMessage) {
	v.rows = slices.Clone(v.rows)
	for i := range v.rows {
		if slices.Equal(v.rows[i].row.Path, path) {
			v.rows[i].row.Value = value
			v.rows[i].row.Origin = "user"
		}
	}
}

func (v settingsView) handleKey(msg tea.KeyMsg) (view, tea.Cmd) {
	last := len(v.rows) - 1
	if !v.loaded || v.err != nil {
		switch msg.String() {
		case "e":
			return v.editFile()
		case "v":
			return v.viewEffective()
		case " ", "space", "enter", "+", "=", "-", "x":
			return v, statusCmd("settings unavailable — e opens the file", true)
		}
		return v, nil
	}
	switch msg.String() {
	case "j", "down":
		v.cursor = clamp(v.cursor+1, 0, last)
	case "k", "up":
		v.cursor = clamp(v.cursor-1, 0, last)
	case "g":
		v.cursor = 0
	case "G":
		v.cursor = clamp(last, 0, last)
	case "h", "left":
		v.moveSection(-1)
	case "l", "right":
		v.moveSection(1)
	case " ", "space", "enter":
		return v.change()
	case "+", "=":
		return v.step(1)
	case "-":
		return v.step(-1)
	case "x":
		return v.reset()
	case "e":
		return v.editFile()
	case "v":
		return v.viewEffective()
	}
	return v, nil
}

// refuse is the status for a knob that cannot be written, or "" when it can.
func (v settingsView) refuse(r knobRow) string {
	name := dotPath(r.row.Path)
	switch {
	case r.row.Origin == "locked" || r.row.LockedOnly:
		return name + " is locked — edit refused"
	case r.row.Origin == "env":
		return name + " is set by env — edit refused"
	case !r.row.Editable:
		return fmt.Sprintf("%s is read-only (%s) — edit refused", name, cleanText(r.row.Origin))
	}
	return ""
}

// precheck runs the refusals shared by every write; ok means a write may
// start.
func (v settingsView) precheck(r knobRow, checkType bool) (cmd tea.Cmd, ok bool) {
	if msg := v.refuse(r); msg != "" {
		return statusCmd(msg, true), false
	}
	if checkType && !isNull(r.row.Value) {
		if got := jsonTypeOf(r.row.Value); got != r.knob.kind.jsonType() {
			return statusCmd(fmt.Sprintf("%s: value is %s, not %s", dotPath(r.row.Path), got, r.knob.kind), true), false
		}
	}
	if v.userPath() == "" {
		return statusCmd("user settings path unknown", true), false
	}
	if v.busy {
		return statusCmd("a settings write is in flight", true), false
	}
	return nil, true
}

func (v settingsView) userPath() string {
	if v.layers == nil {
		return ""
	}
	return v.layers.User.Path
}

// change is space/enter: toggle, cycle or open the number input.
func (v settingsView) change() (view, tea.Cmd) {
	r, ok := v.cur()
	if !ok {
		return v, nil
	}
	if cmd, ok := v.precheck(r, true); !ok {
		return v, cmd
	}
	switch r.knob.kind {
	case knobBool:
		return v.startWrite(r, json.RawMessage(strconv.FormatBool(string(bytes.TrimSpace(r.row.Value)) != "true")))
	case knobEnum:
		var cur string
		_ = json.Unmarshal(r.row.Value, &cur)
		if isNull(r.row.Value) {
			cur = r.knob.def
		}
		next := r.knob.choices[0]
		if i := slices.Index(r.knob.choices, cur); i >= 0 {
			next = r.knob.choices[(i+1)%len(r.knob.choices)]
		}
		raw, _ := json.Marshal(next)
		return v.startWrite(r, raw)
	}
	v.editing = true
	v.fitInput()
	v.input.SetValue("")
	if !isNull(r.row.Value) {
		if r.knob.kind == knobString {
			var s string
			if json.Unmarshal(r.row.Value, &s) == nil {
				v.input.SetValue(s)
			}
		} else {
			v.input.SetValue(compactJSON(r.row.Value))
		}
	}
	v.input.CursorEnd()
	return v, v.input.Focus()
}

// step is +/-: an int knob moves by one, never below its minimum.
func (v settingsView) step(d int) (view, tea.Cmd) {
	r, ok := v.cur()
	if !ok || r.knob.kind != knobInt {
		return v, nil
	}
	if cmd, ok := v.precheck(r, true); !ok {
		return v, cmd
	}
	cur := int(r.knob.min)
	if !isNull(r.row.Value) {
		n, err := strconv.Atoi(string(bytes.TrimSpace(r.row.Value)))
		if err != nil {
			return v, statusCmd(dotPath(r.row.Path)+": value is not an integer", true)
		}
		cur = n
	}
	next := cur + d
	if float64(next) < r.knob.min {
		return v, statusCmd(fmt.Sprintf("%s: minimum is %s", dotPath(r.row.Path), strconv.FormatFloat(r.knob.min, 'f', -1, 64)), true)
	}
	return v.startWrite(r, json.RawMessage(strconv.Itoa(next)))
}

// reset is x: remove the user override so the base value shows again.
func (v settingsView) reset() (view, tea.Cmd) {
	r, ok := v.cur()
	if !ok {
		return v, nil
	}
	name := dotPath(r.row.Path)
	if cmd, ok := v.precheck(r, false); !ok {
		return v, cmd
	}
	if r.row.Origin != "user" {
		return v, statusCmd("no user override for "+name, false)
	}
	v.busy = true
	return v, v.writeCmd(name, r.row.Path, nil, func(doc []byte) ([]byte, error) {
		out, removed, err := deleteJSONPath(doc, r.row.Path)
		if err == nil && !removed {
			err = errors.New("not in the user file")
		}
		return out, err
	})
}

func (v settingsView) startWrite(r knobRow, val json.RawMessage) (view, tea.Cmd) {
	v.busy = true
	return v, v.writeCmd(dotPath(r.row.Path), r.row.Path, val, func(doc []byte) ([]byte, error) {
		return setJSONPath(doc, r.row.Path, val)
	})
}

// writeCmd rewrites the user file through mutate, then re-runs dispatch-config
// and restores the previous bytes when it rejects the result.
func (v settingsView) writeCmd(name string, path []string, val json.RawMessage, mutate func([]byte) ([]byte, error)) tea.Cmd {
	deps, file := v.deps, v.userPath()
	fail := func(format string, a ...any) tea.Msg {
		return settingsWriteMsg{text: name + ": " + fmt.Sprintf(format, a...), err: true}
	}
	return func() tea.Msg {
		file, err := resolveUserPath(file)
		if err != nil {
			return fail("%v", err)
		}
		prev, existed, err := readUserFile(file)
		if err != nil {
			return fail("%v", err)
		}
		next, err := mutate(prev)
		if err != nil {
			return fail("%v", err)
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return fail("%v", err)
		}
		if err := writeFileAtomic(file, next); err != nil {
			return fail("%v", err)
		}
		if _, stderr, err := deps.runner.Run(deps.ctx, deps.bin); err != nil {
			line := data.FailureLine(stderr, err)
			if rerr := restoreUserFile(file, prev, existed); rerr != nil {
				return fail("dispatch-config rejected it: %s — restore failed: %v", line, rerr)
			}
			return fail("dispatch-config rejected it: %s — restored", line)
		}
		text := name + ": user override removed"
		if val != nil {
			text = fmt.Sprintf("%s = %s (user)", name, displayValue(val))
		}
		return settingsWriteMsg{text: text, path: path, value: val, removed: val == nil}
	}
}

func (v settingsView) handleInput(msg tea.KeyMsg) (view, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		v.editing = false
		v.input.Blur()
		return v, nil
	case "enter":
		r, ok := v.cur()
		if !ok {
			return v, nil
		}
		val, err := parseKnobInput(r.knob, v.input.Value())
		if err != nil {
			return v, statusCmd(fmt.Sprintf("%s: %v", dotPath(r.row.Path), err), true)
		}
		if cmd, ok := v.precheck(r, true); !ok {
			return v, cmd
		}
		v.editing = false
		v.input.Blur()
		return v.startWrite(r, val)
	}
	var cmd tea.Cmd
	v.fitInput()
	v.input, cmd = v.input.Update(msg)
	return v, cmd
}

// parseKnobInput validates typed text for an int, number, or string knob.
func parseKnobInput(k knob, s string) (json.RawMessage, error) {
	s = strings.TrimSpace(s)
	if k.kind == knobString {
		if s == "" {
			return nil, errors.New("must not be empty")
		}
		raw, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		return raw, nil
	}
	minText := strconv.FormatFloat(k.min, 'f', -1, 64)
	if k.kind == knobInt {
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, errors.New("not an integer")
		}
		if float64(n) < k.min {
			return nil, fmt.Errorf("must be at least %s", minText)
		}
		return json.RawMessage(strconv.Itoa(n)), nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, errors.New("not a number")
	}
	if f < k.min {
		return nil, fmt.Errorf("must be at least %s", minText)
	}
	return json.RawMessage(strconv.FormatFloat(f, 'f', -1, 64)), nil
}

// editorFields is $VISUAL, else $EDITOR, else vim, split into argv.
func editorFields(getenv func(string) string) []string {
	for _, name := range []string{"VISUAL", "EDITOR"} {
		if f := strings.Fields(getenv(name)); len(f) > 0 {
			return f
		}
	}
	return []string{"vim"}
}

func editorCmd(getenv func(string) string, file string) *exec.Cmd {
	f := editorFields(getenv)
	return exec.Command(f[0], append(f[1:], file)...)
}

// viewerCmd is the editor on file, read-only where the editor has a flag.
func viewerCmd(getenv func(string) string, file string) *exec.Cmd {
	f := editorFields(getenv)
	args := f[1:]
	switch filepath.Base(f[0]) {
	case "vim", "nvim", "vi", "view", "gvim":
		args = append(slices.Clone(args), "-R")
	}
	return exec.Command(f[0], append(args, file)...)
}

// editFile is e: the user settings file in the editor.
func (v settingsView) editFile() (view, tea.Cmd) {
	file := v.userPath()
	if file == "" {
		return v, statusCmd("user settings path unknown", true)
	}
	if v.busy {
		return v, statusCmd("a settings write is in flight", true)
	}
	if err := ensureUserFile(file); err != nil {
		return v, statusCmd("settings: "+err.Error(), true)
	}
	return v, v.deps.exec(editorCmd(v.deps.getenv, file), func(err error) tea.Msg {
		return editorDoneMsg{err: err}
	})
}

// ensureUserFile creates a missing user file as an empty object.
func ensureUserFile(file string) error {
	if _, err := os.Stat(file); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte("{}\n"), 0o644)
}

// editorDone re-enables mouse reporting on every path: bubbletea turns it off
// around the editor and does not restore it.
func (v settingsView) editorDone(msg editorDoneMsg) (view, tea.Cmd) {
	if msg.effective {
		_ = os.Remove(msg.tmp)
		if msg.err != nil {
			return v, tea.Batch(tea.EnableMouseCellMotion, statusCmd("editor: "+msg.err.Error(), true))
		}
		return v, tea.EnableMouseCellMotion
	}
	if msg.err != nil {
		return v, tea.Batch(tea.EnableMouseCellMotion, statusCmd("editor: "+msg.err.Error(), true), requestSettings)
	}
	deps := v.deps
	return v, tea.Batch(tea.EnableMouseCellMotion, func() tea.Msg {
		if _, stderr, err := deps.runner.Run(deps.ctx, deps.bin); err != nil {
			return settingsWriteMsg{
				text: "dispatch-config: " + data.FailureLine(stderr, err) + " — your edits are kept; e reopens it",
				err:  true,
			}
		}
		return settingsWriteMsg{text: "settings saved"}
	})
}

// viewEffective is v: the merged document in a read-only temp copy.
func (v settingsView) viewEffective() (view, tea.Cmd) {
	deps := v.deps
	return v, func() tea.Msg {
		stdout, stderr, err := deps.runner.Run(deps.ctx, deps.bin)
		if err != nil {
			return actionMsg{text: "dispatch-config: " + data.FailureLine(stderr, err), err: true}
		}
		f, err := os.CreateTemp(deps.tempDir, "crew-dash-settings-*.json")
		if err != nil {
			return actionMsg{text: "settings: " + err.Error(), err: true}
		}
		_, werr := f.Write(stdout)
		cerr := f.Close()
		if err := errors.Join(werr, cerr, os.Chmod(f.Name(), 0o400)); err != nil {
			_ = os.Remove(f.Name())
			return actionMsg{text: "settings: " + err.Error(), err: true}
		}
		return effectiveReadyMsg{path: f.Name()}
	}
}

func (v settingsView) Keys() []key.Binding {
	if v.editing {
		return []key.Binding{
			key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "apply")),
			key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		}
	}
	return []key.Binding{
		key.NewBinding(key.WithKeys("j", "k"), key.WithHelp("j/k", "move")),
		key.NewBinding(key.WithKeys("h", "l"), key.WithHelp("h/l", "section")),
		key.NewBinding(key.WithKeys(" ", "enter"), key.WithHelp("space", "change")),
		key.NewBinding(key.WithKeys("+", "-"), key.WithHelp("+/-", "adjust")),
		key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "reset")),
		key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "edit file")),
		key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "view all")),
		key.NewBinding(key.WithKeys("click"), key.WithHelp("click/wheel", "mouse")),
	}
}

func (v settingsView) Selection() data.Selection {
	r, ok := v.cur()
	if !ok {
		return data.SettingRow{}
	}
	return r.row
}

func (v settingsView) Capturing() bool {
	return v.editing
}

func (v settingsView) View(w, h int) string {
	*v.size = ovSize{w, h}
	lines := v.headerLines(w)
	if !v.loaded {
		lines = append(lines, loadingLine(srcSettings, w))
		return strings.Join(normalizeFrame(strings.Join(lines, "\n"), h, w), "\n")
	}
	if v.err != nil {
		lines = append(lines, truncateLine("unavailable: "+cleanText(*v.err), w))
		return strings.Join(normalizeFrame(strings.Join(lines, "\n"), h, w), "\n")
	}

	g := v.layout(w, h)
	if g.stripY >= 0 {
		lines = append(lines, v.stripLine(g))
	}
	form := v.formLines(g)
	for y := range g.bodyH {
		line := ""
		if y < len(form) {
			line = form[y]
		}
		if g.sidebar {
			line = v.sidebarCell(g, y) + "│" + line
		}
		lines = append(lines, line)
	}
	return strings.Join(normalizeFrame(strings.Join(lines, "\n"), h, w), "\n")
}

func (v settingsView) headerLines(w int) []string {
	var out []string
	if v.layers != nil {
		locked := "none"
		if v.layers.Locked != nil {
			locked = *v.layers.Locked
		}
		present := "absent"
		if v.layers.User.Present {
			present = "present"
		}
		out = append(out,
			truncateLine(headerStyle.Render("layers:")+" default "+cleanText(v.layers.Base), w),
			truncateLine("        user    "+cleanText(v.layers.User.Path)+" ("+present+")", w),
			truncateLine("        locked  "+cleanText(locked), w),
		)
	}
	for _, warn := range v.warnings {
		out = append(out, truncateLine(warnStyle.Render("warning: "+cleanText(warn)), w))
	}
	return out
}

// settingsSection is a run of consecutive rows sharing a knob section.
type settingsSection struct {
	name     string
	first, n int
}

func (v settingsView) sections() []settingsSection {
	var out []settingsSection
	for i, r := range v.rows {
		if n := len(out); n > 0 && out[n-1].name == r.knob.section {
			out[n-1].n++
			continue
		}
		out = append(out, settingsSection{name: r.knob.section, first: i, n: 1})
	}
	return out
}

// selectedSection is the index of the section holding the cursor row.
func selectedSection(secs []settingsSection, cursor int) int {
	for i, s := range secs {
		if cursor < s.first+s.n {
			return i
		}
	}
	return max(len(secs)-1, 0)
}

// moveSection puts the cursor on the first row of the section d away.
func (v *settingsView) moveSection(d int) {
	secs := v.sections()
	if len(secs) == 0 {
		return
	}
	v.cursor = secs[clamp(selectedSection(secs, v.cursor)+d, 0, len(secs)-1)].first
}

// settingsRowSpan is one form row's place in the form: its row index, first
// line y (frame coordinates) and line count (label line plus help line).
type settingsRowSpan struct{ idx, y, lines int }

// settingsGeom is the drawn Settings layout, shared by View and the mouse
// handler so a click lands on what was painted.
type settingsGeom struct {
	secs         []settingsSection
	sel          int
	sidebar      bool
	sideW        int
	stripY       int      // -1 without the narrow section strip
	strip        [][2]int // per section: [x0,x1) on the strip, {-1,-2} when scrolled out
	sideOff      int      // first section drawn in the sidebar
	bodyY, bodyH int
	formX, formW int
	labelW       int
	rows         []settingsRowSpan
}

const settingsSidebarMinW = 60

func (v settingsView) layout(w, h int) settingsGeom {
	g := settingsGeom{secs: v.sections(), stripY: -1}
	g.sel = selectedSection(g.secs, v.cursor)
	g.bodyY = len(v.headerLines(w))
	if len(g.secs) == 0 {
		return g
	}
	if w >= settingsSidebarMinW {
		g.sidebar = true
		widest := 0
		for _, s := range g.secs {
			widest = max(widest, ansi.StringWidth(s.name))
		}
		g.sideW = min(widest+4, w/3)
		g.formX = g.sideW + 1
	} else {
		g.stripY = g.bodyY
		g.bodyY++
		g.strip = stripSpans(g.secs, g.sel, w)
	}
	g.bodyH = max0(h - g.bodyY)
	g.formW = max0(w - g.formX)
	if g.sidebar {
		g.sideOff = windowOffset(g.sel, len(g.secs), g.bodyH)
	}

	sec := g.secs[g.sel]
	ctlW, badgeW := 0, 0
	for i := sec.first; i < sec.first+sec.n; i++ {
		r := v.rows[i]
		g.labelW = max(g.labelW, ansi.StringWidth(r.displayName()))
		badgeW = max(badgeW, ansi.StringWidth(rowBadge(r)))
		switch r.knob.kind {
		case knobBool:
			ctlW = max(ctlW, 3)
		case knobEnum:
			for _, c := range r.knob.choices {
				ctlW = max(ctlW, ansi.StringWidth(c)+4)
			}
		default:
			ctlW = max(ctlW, 8)
		}
	}
	// the value column is sized to what the section draws; the label takes
	// what is left but never less than two fifths of the form.
	widest := g.labelW
	g.labelW = max0(min(widest, max(g.formW-2-2-ctlW-badgeW-1, min(widest, g.formW*2/5))))

	roomy := g.bodyH >= 2*sec.n
	helpBelowCursor := !roomy && sec.n < g.bodyH
	offset := windowOffset(v.cursor-sec.first, sec.n, g.bodyH)
	y := g.bodyY
	for i := offset; i < sec.n && y < g.bodyY+g.bodyH; i++ {
		span := settingsRowSpan{idx: sec.first + i, y: y, lines: 1}
		if roomy || (helpBelowCursor && sec.first+i == v.cursor) {
			span.lines = 2
		}
		g.rows = append(g.rows, span)
		y += span.lines
	}
	return g
}

// stripSpans places the sections on a w-wide strip starting at the first
// section that keeps the selected one inside [0,w); earlier ones scroll out.
func stripSpans(secs []settingsSection, sel, w int) [][2]int {
	spans := make([][2]int, len(secs))
	for first := 0; first <= sel; first++ {
		x := 0
		fits := true
		for i := range spans {
			spans[i] = [2]int{-1, -2}
			if i < first {
				continue
			}
			end := x + ansi.StringWidth(secs[i].name)
			if i == sel && end > w && first < sel {
				fits = false
				break
			}
			if x < w {
				spans[i] = [2]int{x, min(end, w)}
			}
			x = end + 1
		}
		if fits {
			break
		}
	}
	return spans
}

func (v settingsView) stripLine(g settingsGeom) string {
	var b strings.Builder
	x := 0
	for i, s := range g.secs {
		sp := g.strip[i]
		if sp[0] < 0 {
			continue
		}
		st := tabInactiveStyle
		if i == g.sel {
			st = tabActiveStyle
		}
		b.WriteString(strings.Repeat(" ", sp[0]-x))
		b.WriteString(st.Render(truncateLine(s.name, sp[1]-sp[0])))
		x = sp[1]
	}
	return b.String()
}

// sidebarCell is sidebar row y (relative to the body), exactly sideW cells.
func (v settingsView) sidebarCell(g settingsGeom, y int) string {
	y += g.sideOff
	if y >= len(g.secs) {
		return strings.Repeat(" ", g.sideW)
	}
	name := truncateLine(g.secs[y].name, max0(g.sideW-2))
	if y == g.sel {
		return padRight(cursorStyle.Render("›")+" "+cursorStyle.Render(name), g.sideW)
	}
	return padRight("  "+name, g.sideW)
}

var helpStyle = lipgloss.NewStyle().Faint(true)

func rowLocked(r knobRow) bool { return r.row.Origin == "locked" || r.row.LockedOnly }

// formLines paints the form rows into the body area, one string per body
// line.
func (v settingsView) formLines(g settingsGeom) []string {
	out := make([]string, g.bodyH)
	for _, span := range g.rows {
		r := v.rows[span.idx]
		selected := span.idx == v.cursor
		out[span.y-g.bodyY] = v.formRow(g, r, selected)
		if span.lines < 2 {
			continue
		}
		help := r.knob.help
		if rowLocked(r) {
			help = "set in nix-config"
		}
		out[span.y-g.bodyY+1] = "    " + helpStyle.Render(truncateLine(help, max0(g.formW-4)))
	}
	return out
}

// control is the row's value as an input: a checkbox, an enum picker, or the
// plain value (the text input while it is being edited).
func (v settingsView) control(r knobRow, selected bool, room int) string {
	switch {
	case selected && v.editing:
		in := v.input
		in.Width = max(room-1, 1)
		// CursorStart first: SetCursor only rescrolls when the cursor leaves the
		// old window, which a narrower width does not guarantee.
		p := in.Position()
		in.CursorStart()
		in.SetCursor(p)
		return in.View()
	case r.knob.kind == knobBool:
		if string(bytes.TrimSpace(r.row.Value)) == "true" {
			return "[x]"
		}
		return "[ ]"
	}
	value := displayValue(r.row.Value)
	if slices.Equal(r.knob.path, kpath("dispatcherAgent")) {
		value = engineLabel(value)
	}
	if r.knob.kind == knobEnum {
		return "‹ " + value + " ›"
	}
	return value
}

func rowBadge(r knobRow) string {
	badge := badgeText(r.row.Origin)
	if r.row.Origin != "base" {
		badge += " ●"
	}
	return badge
}

// ctlRoom is how many cells of a row's control column survive alignRight.
func (g settingsGeom) ctlRoom(r knobRow) int {
	w := max0(g.formW - 2)
	badge := rowBadge(r)
	room := w - min(ansi.StringWidth(badge), w)
	if badge != "" {
		room--
	}
	return max0(room - g.labelW - 2)
}

// fitInput sizes the text input to its control column, one cell short for
// the cursor, so a long value scrolls instead of being cut by alignRight.
func (v *settingsView) fitInput() {
	if v.size.w == 0 {
		return
	}
	r, ok := v.cur()
	if !ok {
		return
	}
	g := v.layout(v.size.w, v.size.h)
	v.input.Width = max(g.ctlRoom(r)-1, 1)
}

// label is the row name cut to the label column from the left, so the
// distinguishing tail (engine, knob) stays visible.
func (g settingsGeom) label(r knobRow) string {
	name := r.displayName()
	if ansi.StringWidth(name) <= g.labelW {
		return name
	}
	if g.labelW < 2 {
		return truncateLine(name, g.labelW)
	}
	cut := ansi.StringWidth(name) - g.labelW + 1
	out := ansi.TruncateLeft(name, cut, "…")
	if ansi.StringWidth(out) > g.labelW {
		// a cut inside a double-width grapheme keeps the whole grapheme.
		out = ansi.TruncateLeft(name, cut+1, "…")
	}
	return out
}

func (v settingsView) formRow(g settingsGeom, r knobRow, selected bool) string {
	prefix := "  "
	if selected {
		prefix = cursorStyle.Render("›") + " "
	}
	label := padRight(g.label(r), g.labelW)
	badge := rowBadge(r)
	left, badgeOut := alignRight(label+"  "+v.control(r, selected, g.ctlRoom(r)), badge, max0(g.formW-2))
	if selected && v.editing {
		return prefix + left + badgeStyle(r.row.Origin).Render(badgeOut)
	}
	st := leafStyle
	if rowLocked(r) {
		st = helpStyle
	}
	return prefix + st.Render(left) + badgeStyle(r.row.Origin).Render(badgeOut)
}

func (v settingsView) handleMouse(msg tea.MouseMsg) (view, tea.Cmd) {
	if v.editing || !v.loaded || v.err != nil || v.busy || msg.Action != tea.MouseActionPress {
		return v, nil
	}
	g := v.layout(v.size.w, v.size.h)
	if len(g.secs) == 0 {
		return v, nil
	}
	last := len(v.rows) - 1
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		d := 1
		if msg.Button == tea.MouseButtonWheelUp {
			d = -1
		}
		if g.overSections(msg.X, msg.Y) {
			v.moveSection(d)
		} else {
			v.cursor = clamp(v.cursor+d, 0, last)
		}
	case tea.MouseButtonLeft:
		if i, ok := g.sectionAt(msg.X, msg.Y); ok {
			v.cursor = g.secs[i].first
			return v, nil
		}
		return v.clickRow(g, msg.X, msg.Y)
	}
	return v, nil
}

// overSections reports whether (x, y) is on the sidebar or the section strip.
func (g settingsGeom) overSections(x, y int) bool {
	if g.sidebar {
		return x < g.sideW && y >= g.bodyY
	}
	return y == g.stripY
}

// sectionAt is the section under (x, y).
func (g settingsGeom) sectionAt(x, y int) (int, bool) {
	if g.sidebar {
		i := y - g.bodyY + g.sideOff
		return i, y >= g.bodyY && x < g.sideW && i >= 0 && i < len(g.secs)
	}
	if y != g.stripY {
		return 0, false
	}
	for i, span := range g.strip {
		if x >= span[0] && x <= span[1] && x < g.formW+g.formX {
			return i, true
		}
	}
	return 0, false
}

// clickRow selects the form row under (x, y); a click on a bool's checkbox
// also toggles it, through the same write path as space.
func (v settingsView) clickRow(g settingsGeom, x, y int) (view, tea.Cmd) {
	if x < g.formX {
		return v, nil
	}
	for _, span := range g.rows {
		if y < span.y || y >= span.y+span.lines {
			continue
		}
		v.cursor = span.idx
		ctlX := g.formX + 2 + g.labelW + 2
		drawn := min(3, g.ctlRoom(v.rows[span.idx]))
		if y == span.y && v.rows[span.idx].knob.kind == knobBool && x >= ctlX && x < ctlX+drawn {
			return v.change()
		}
		return v, nil
	}
	return v, nil
}

package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Preset is a named, fixed set of grants the owner attaches to a repo.
type Preset struct {
	Name          string
	Grants        []string
	Defaultable   bool
	RequiresUntil bool
	MaxTTL        time.Duration // 0 = unbounded
	Attachable    bool
	Unavailable   string // attach's refusal when !Attachable
}

// Catalog is every preset; no file can add one or change its grants.
var Catalog = []Preset{
	{Name: "merge-on-green", Grants: []string{"merge"}, Defaultable: true, Attachable: true},
	{Name: "follow-ups", Grants: []string{"follow-ups"}, Defaultable: true, Attachable: true},
	{Name: "idle-pickup", Grants: []string{"idle-pickup"},
		Unavailable: "preset idle-pickup is not available yet — phase 2 adds the dispatcher's idle pickup it grants"},
	{Name: "night", Grants: []string{"merge", "idle-pickup"}, RequiresUntil: true, MaxTTL: 24 * time.Hour,
		Unavailable: "preset night is not available yet — phase 2 adds the dispatcher's idle pickup it grants"},
	{Name: "auto-deploy", Grants: []string{"deploy:<target>"}, RequiresUntil: true, MaxTTL: 7 * 24 * time.Hour,
		Unavailable: "preset auto-deploy is not available yet — phase 3 adds the deploy step it grants"},
}

// LookupPreset is the catalog preset called name.
func LookupPreset(name string) (Preset, bool) {
	for _, p := range Catalog {
		if p.Name == name {
			return p, true
		}
	}
	return Preset{}, false
}

// Attachment states.
const (
	StateAttached = "attached"
	StateDetached = "detached"
)

// Attachment is one preset's record in a repo: an attach, or a detached
// tombstone that keeps a default off.
type Attachment struct {
	Preset string `json:"preset"`
	State  string `json:"state"`
	Repo   string `json:"repo"`
	By     string `json:"by"`
	Host   string `json:"host"`
	UID    int    `json:"uid"`
	TTY    string `json:"tty"`
	At     string `json:"at"`
	Until  string `json:"until,omitempty"`
	// Prior is what the repo returns to when Until passes.
	Prior string `json:"prior,omitempty"`
}

// ErrNoAttachment is wrapped by LoadAttachment when the repo has no record of
// the preset.
var ErrNoAttachment = errors.New("no attachment record")

// presetsDir is the presets dir of common's repo, the policy dir holding it,
// and the repo realpath.
func presetsDir(common string, getenv func(string) string) (pdir, dir, real string, err error) {
	if dir, real, err = Dir(common, getenv); err != nil {
		return "", "", "", err
	}
	return filepath.Join(dir, "presets"), dir, real, nil
}

// LoadAttachment reads preset's record of common's repo when it is valid,
// expired or not. A missing record wraps ErrNoAttachment; any other error is
// why the record is refused.
func LoadAttachment(common, preset string, o Options) (Attachment, error) {
	if reason := ValidName(preset); reason != "" {
		return Attachment{}, errors.New(reason)
	}
	pdir, dir, real, err := presetsDir(common, o.Getenv)
	if err != nil {
		return Attachment{}, err
	}
	file := filepath.Join(pdir, preset+".json")
	err = checkDir(dir)
	if err == nil {
		err = checkDir(pdir)
	}
	var data []byte
	var owner int
	if err == nil {
		data, owner, err = readOwned(file, o.UID())
	}
	if errors.Is(err, fs.ErrNotExist) {
		return Attachment{}, fmt.Errorf("%w for preset %s in this repo", ErrNoAttachment, preset)
	}
	if err != nil {
		return Attachment{}, err
	}
	var a Attachment
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return Attachment{}, fmt.Errorf("the file %s is not an attachment record: %v", file, err)
	}
	if err := checkRecord(a, preset, real); err != nil {
		return Attachment{}, err
	}
	if a.UID != owner {
		return Attachment{}, fmt.Errorf("the record's uid %d is not the file owner %d", a.UID, owner)
	}
	return a, nil
}

// checkRecord holds a decoded record of preset in the repo real to the
// catalog and to its own fields; the file's owner and mode are the reader's.
func checkRecord(a Attachment, preset, real string) error {
	for _, f := range []struct{ field, v string }{
		{"preset", a.Preset}, {"state", a.State}, {"repo", a.Repo}, {"by", a.By}, {"host", a.Host}, {"tty", a.TTY}, {"at", a.At},
	} {
		if f.v == "" {
			return errors.New("the record has no " + f.field)
		}
	}
	p, known := LookupPreset(a.Preset)
	switch {
	case a.Preset != preset:
		return fmt.Errorf("the record's preset %q is not its file name %q", a.Preset, preset)
	case !known:
		return fmt.Errorf("preset %s is not in the catalog", oneLine(a.Preset))
	case a.Repo != real:
		return fmt.Errorf("the record's repo %q is not this repo %q", a.Repo, real)
	case a.State != StateAttached && a.State != StateDetached:
		return fmt.Errorf("the record's state %q is neither attached nor detached", a.State)
	}
	at, err := time.Parse(time.RFC3339, a.At)
	if err != nil {
		return fmt.Errorf("the record's at %q is not an RFC 3339 time", a.At)
	}
	if err := checkUntil(a, p, at); err != nil {
		return err
	}
	if a.State == StateAttached && !p.Attachable {
		return fmt.Errorf("preset %s is not attachable in this build", p.Name)
	}
	return nil
}

// checkUntil holds a record's until and prior to its preset's rules.
func checkUntil(a Attachment, p Preset, at time.Time) error {
	if a.State == StateDetached {
		switch {
		case a.Until != "":
			return errors.New("a detached record has no until")
		case a.Prior != "":
			return errors.New("a detached record has no prior")
		}
		return nil
	}
	if a.Until == "" {
		switch {
		case p.RequiresUntil:
			return fmt.Errorf("preset %s requires an until", p.Name)
		case a.Prior != "":
			return errors.New("the record has a prior but no until")
		}
		return nil
	}
	until, err := time.Parse(time.RFC3339, a.Until)
	if err != nil {
		return fmt.Errorf("the record's until %q is not an RFC 3339 time", a.Until)
	}
	life := until.Sub(at)
	switch {
	case life <= 0:
		return fmt.Errorf("the record's until %s is not after its at %s", a.Until, a.At)
	case p.MaxTTL > 0 && life > p.MaxTTL:
		return fmt.Errorf("the record's lifetime %s is over preset %s's maximum %s", life, p.Name, p.MaxTTL)
	case a.Prior != "" && a.Prior != StateDetached:
		return fmt.Errorf("the record's prior %q is not detached", a.Prior)
	}
	return nil
}

// beforeAttachRename lets a test land a write between attach's first steps and
// its re-read of the record, which happens under the presets lock.
var beforeAttachRename func()

// writeAttachment stores a as its preset's record of common's repo, replacing
// any, and returns what it stored; a record that does not read back is an
// error. Writers take an exclusive lock on the presets dir; a non-nil recheck
// revises a from the record as it is under that lock, before the rename.
func writeAttachment(common string, a Attachment, o Options, recheck func(Attachment) Attachment) (Attachment, error) {
	if reason := ValidName(a.Preset); reason != "" {
		return Attachment{}, errors.New(reason)
	}
	pdir, dir, real, err := presetsDir(common, o.Getenv)
	if err != nil {
		return Attachment{}, err
	}
	// Each level is checked before the next is made, so a symlinked policy dir
	// never gets a presets dir created through it.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Attachment{}, err
	}
	if err := ownDir(dir); err != nil {
		return Attachment{}, err
	}
	if err := os.Mkdir(pdir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return Attachment{}, err
	}
	if err := ownDir(pdir); err != nil {
		return Attachment{}, err
	}
	if recheck != nil && beforeAttachRename != nil {
		beforeAttachRename()
	}
	lock, err := os.OpenFile(filepath.Join(pdir, ".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return Attachment{}, err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return Attachment{}, err
	}
	tmp, err := os.CreateTemp(pdir, "."+a.Preset+".*.tmp")
	if err != nil {
		return Attachment{}, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op once the rename moved it
	if recheck != nil {
		a = recheck(a)
	}
	if err := checkRecord(a, a.Preset, real); err != nil {
		return Attachment{}, err
	}
	if err := writeTemp(tmp, a); err != nil {
		return Attachment{}, err
	}
	file := filepath.Join(pdir, a.Preset+".json")
	if err := os.Rename(tmp.Name(), file); err != nil {
		return Attachment{}, err
	}
	if _, err := LoadAttachment(common, a.Preset, o); err != nil {
		return Attachment{}, fmt.Errorf("wrote %s, but it does not read back: %w", file, err)
	}
	return a, nil
}

// parseUntil reads an --until value: an RFC 3339 time, or a positive Go
// duration from now.
func parseUntil(s string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return time.Time{}, fmt.Errorf("--until %q is neither an RFC 3339 time nor a duration such as 8h", s)
	}
	if d <= 0 {
		return time.Time{}, fmt.Errorf("--until %q is not a positive duration", s)
	}
	return now.Add(d).UTC(), nil
}

// Preset state sources.
const (
	SourceAttached = "attached"
	SourceDefault  = "default"
	SourceDetached = "detached"
	SourceExpired  = "expired"
	SourceAbsent   = "absent"
	SourceRefused  = "refused"
)

// PresetState is one preset's resolution in a repo. Record is the record
// behind an attached, detached or expired state; Reason is a refused record's
// refusal.
type PresetState struct {
	Preset  Preset
	Source  string
	InForce bool
	Record  *Attachment
	Reason  string
}

// defaultSet reads the owner's policy.defaults at most once.
type defaultSet struct {
	read     func() ([]string, error)
	done     bool
	names    map[string]bool
	warnings []string
	err      error
}

func (d *defaultSet) get() (map[string]bool, error) {
	if d.done {
		return d.names, d.err
	}
	d.done = true
	if d.read == nil {
		d.err = errors.New("no settings reader")
		return nil, d.err
	}
	names, err := d.read()
	if err != nil {
		d.err = err
		return nil, err
	}
	d.names = map[string]bool{}
	for _, n := range names {
		p, ok := LookupPreset(n)
		switch {
		case !ok:
			d.warnings = append(d.warnings, "settings policy.defaults names "+oneLine(n)+", which is not a preset; ignored")
		case !p.Defaultable:
			d.warnings = append(d.warnings, "settings policy.defaults names "+p.Name+", which is not defaultable; ignored")
		default:
			d.names[n] = true
		}
	}
	return d.names, nil
}

// report is the settings problems to print: each dropped name, then an
// unreadable setting.
func (d *defaultSet) report() []string {
	if d.err == nil {
		return d.warnings
	}
	return append(d.warnings, "cannot read the owner's policy.defaults, so no preset is on by default — "+oneLine(d.err.Error()))
}

// ResolvePreset is p's state in common's repo. It reads o.Defaults only when
// no record decides; when that read fails, it returns the state p has without
// defaults together with the read's error.
func ResolvePreset(common string, p Preset, o Options) (PresetState, error) {
	defs := &defaultSet{read: o.Defaults}
	s, err := resolvePreset(common, p, o, defs)
	if err != nil {
		return PresetState{}, err
	}
	if defs.err != nil {
		return s, defs.err
	}
	return s, nil
}

// Resolve is every catalog preset's state in common's repo, in catalog order,
// and the settings problems to report.
func Resolve(common string, o Options) (states []PresetState, warnings []string, err error) {
	defs := &defaultSet{read: o.Defaults}
	for _, p := range Catalog {
		s, err := resolvePreset(common, p, o, defs)
		if err != nil {
			return nil, nil, err
		}
		states = append(states, s)
	}
	return states, defs.report(), nil
}

// resolvePreset leaves an unreadable defaults setting in defs.err and resolves
// as if nothing were on by default.
func resolvePreset(common string, p Preset, o Options, defs *defaultSet) (PresetState, error) {
	if _, _, err := Dir(common, o.Getenv); err != nil {
		return PresetState{}, err
	}
	s := PresetState{Preset: p, Source: SourceAbsent}
	a, err := LoadAttachment(common, p.Name, o)
	switch {
	case errors.Is(err, ErrNoAttachment):
	case err != nil:
		return PresetState{Preset: p, Source: SourceRefused, Reason: err.Error()}, nil
	case a.State == StateDetached:
		return PresetState{Preset: p, Source: SourceDetached, Record: &a}, nil
	case a.Until == "":
		return PresetState{Preset: p, Source: SourceAttached, InForce: true, Record: &a}, nil
	default:
		// LoadAttachment validated Until.
		until, _ := time.Parse(time.RFC3339, a.Until)
		if o.Now().Before(until) {
			return PresetState{Preset: p, Source: SourceAttached, InForce: true, Record: &a}, nil
		}
		s = PresetState{Preset: p, Source: SourceExpired, Record: &a}
		// The repo returns to the tombstone it had before the attach.
		if a.Prior == StateDetached {
			return s, nil
		}
	}
	if !p.Defaultable {
		return s, nil
	}
	if names, err := defs.get(); err == nil && names[p.Name] {
		return PresetState{Preset: p, Source: SourceDefault, InForce: true}, nil
	}
	return s, nil
}

// stampAttachment is a record of preset in common's repo, stamped with the
// provenance a free-text record gets.
func stampAttachment(common, preset, state string, o Options) (Attachment, error) {
	r, err := stamp(common, preset, "", o)
	if err != nil {
		return Attachment{}, err
	}
	return Attachment{Preset: preset, State: state, Repo: r.Repo, By: r.By, Host: r.Host, UID: r.UID, TTY: r.TTY, At: r.At}, nil
}

// priorFor is the prior an attach until `until` stores over preset's current
// record in common's repo: detached when that record is off for the repo's
// own reasons.
func priorFor(common, preset, until string, o Options) string {
	if until == "" {
		return ""
	}
	cur, err := LoadAttachment(common, preset, o)
	switch {
	case errors.Is(err, ErrNoAttachment):
		return ""
	case err != nil, cur.State == StateDetached, cur.Prior == StateDetached:
		return StateDetached
	}
	return ""
}

// attachUntil is an --until value as the record's until; "" for none.
func attachUntil(p Preset, s string, now time.Time) (string, error) {
	if s == "" {
		if p.RequiresUntil {
			return "", fmt.Errorf("preset %s requires --until", p.Name)
		}
		return "", nil
	}
	until, err := parseUntil(s, now)
	if err != nil {
		return "", err
	}
	until = until.Truncate(time.Second)
	switch {
	case until.Year() > 9999:
		return "", fmt.Errorf("--until %s is past year 9999", s)
	case !until.After(now):
		return "", fmt.Errorf("--until %s is not in the future", s)
	case p.MaxTTL > 0 && until.Sub(now) > p.MaxTTL:
		return "", fmt.Errorf("--until %s is over preset %s's maximum lifetime %s", s, p.Name, p.MaxTTL)
	}
	return until.Format(time.RFC3339), nil
}

// attach writes an attached record of req.Preset in each requested repo. Only
// the owner attaches: every preset widens what agents may do.
func attach(ctx context.Context, req Request, common string, stdout, stderr io.Writer, o Options) int {
	fail := func(msg string) int {
		say(stderr, "crew: policy: %s\n", msg)
		return 1
	}
	if reason := OwnerRefusal(ctx, o); reason != "" {
		return fail(reason)
	}
	p, ok := LookupPreset(req.Preset)
	if !ok {
		return fail("unknown preset " + oneLine(req.Preset))
	}
	if !p.Attachable {
		return fail(p.Unavailable)
	}
	// One clock read, in whole seconds as at and until are stored, so until
	// stays after at.
	now := o.Now().UTC().Truncate(time.Second)
	until, err := attachUntil(p, req.Until, now)
	if err != nil {
		return fail(oneLine(err.Error()))
	}
	commons, msg := resolveCommons(ctx, common, req.Repos)
	if msg != "" {
		return fail(msg)
	}
	recs := make([]Attachment, len(commons))
	for i, c := range commons {
		if recs[i], err = stampAttachment(c, p.Name, StateAttached, o); err != nil {
			return fail("cannot attach preset " + p.Name + " — " + oneLine(err.Error()) + "; nothing attached")
		}
		recs[i].At = now.Format(time.RFC3339)
		recs[i].Until = until
	}
	defs := &defaultSet{read: o.Defaults}
	defer report(stderr, defs)
	var done []string
	for i, c := range commons {
		a, err := writeAttachment(c, recs[i], o, func(a Attachment) Attachment {
			a.Prior = priorFor(c, p.Name, a.Until, o)
			return a
		})
		if err != nil {
			return fail(partial("attach", p.Name, c, done, err))
		}
		line := "attached preset " + p.Name + " in " + oneLine(RepoLabel(a.Repo)) + " — by " +
			oneLine(a.By) + "@" + oneLine(a.Host) + " from " + oneLine(a.TTY) + " at " + a.At
		if a.Until != "" {
			line += ", until " + a.Until
		}
		line += "; grants " + strings.Join(p.Grants, ", ")
		if a.Until != "" && a.Prior == "" && p.Defaultable {
			if names, err := defs.get(); err == nil && names[p.Name] {
				line += "; it is also on by default, so it stays on after " + a.Until
			}
		}
		say(stdout, "%s\n", line)
		done = append(done, RepoLabel(a.Repo))
	}
	return 0
}

// detach writes a detached tombstone of req.Preset in each requested repo.
// It only narrows, so anyone may detach.
func detach(ctx context.Context, req Request, common string, stdout, stderr io.Writer, o Options) int {
	fail := func(msg string) int {
		say(stderr, "crew: policy: %s\n", msg)
		return 1
	}
	p, ok := LookupPreset(req.Preset)
	if !ok {
		return fail("unknown preset " + oneLine(req.Preset))
	}
	commons, msg := resolveCommons(ctx, common, req.Repos)
	if msg != "" {
		return fail(msg)
	}
	recs := make([]Attachment, len(commons))
	for i, c := range commons {
		var err error
		if recs[i], err = stampAttachment(c, p.Name, StateDetached, o); err != nil {
			return fail("cannot detach preset " + p.Name + " — " + oneLine(err.Error()) + "; nothing detached")
		}
	}
	defs := &defaultSet{read: o.Defaults}
	defer report(stderr, defs)
	var done []string
	for i, c := range commons {
		s, err := resolvePreset(c, p, o, defs)
		if err == nil {
			_, err = writeAttachment(c, recs[i], o, nil)
		}
		if err != nil {
			return fail(partial("detach", p.Name, c, done, err))
		}
		a := recs[i]
		say(stdout, "detached preset %s in %s (it was %s) — by %s@%s from %s\n",
			p.Name, oneLine(RepoLabel(a.Repo)), s.Source, oneLine(a.By), oneLine(a.Host), oneLine(a.TTY))
		done = append(done, RepoLabel(a.Repo))
	}
	return 0
}

// partial is the refusal of a write that failed in common's repo after the
// repos in done were changed.
func partial(verb, preset, common string, done []string, err error) string {
	msg := "cannot " + verb + " preset " + preset + " in " + oneLine(RepoLabel(common)) + " — " + oneLine(err.Error())
	if len(done) > 0 {
		msg += "; already " + verb + "ed in " + oneLine(strings.Join(done, ", "))
	}
	return msg
}

// report prints the settings problems defs met, one per line.
func report(stderr io.Writer, defs *defaultSet) {
	for _, w := range defs.report() {
		say(stderr, "crew: policy: %s\n", w)
	}
}

// textElement is a free-text record as a list --json element.
type textElement struct {
	Kind string `json:"kind"`
	Record
}

// presetElement is a preset state as a list --json element; a default has no
// record, so it carries only the first six fields.
type presetElement struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Grants  []string `json:"grants"`
	Source  string   `json:"source"`
	InForce bool     `json:"in_force"`
	Repo    string   `json:"repo"`
	By      string   `json:"by,omitempty"`
	Host    string   `json:"host,omitempty"`
	UID     *int     `json:"uid,omitempty"`
	TTY     string   `json:"tty,omitempty"`
	At      string   `json:"at,omitempty"`
	Until   string   `json:"until,omitempty"`
}

// ListJSON is list --json's elements for common's repo: each free-text record
// in force, then each preset that is attached, default, detached or expired.
// Warnings are the refused records and settings problems, for stderr.
func ListJSON(common string, o Options) (elems []any, warnings []string, err error) {
	in, warnings, err := List(common, o)
	if err != nil {
		return nil, nil, err
	}
	states, settings, err := Resolve(common, o)
	if err != nil {
		return nil, nil, err
	}
	_, real, err := Dir(common, o.Getenv)
	if err != nil {
		return nil, nil, err
	}
	elems = []any{}
	for _, r := range in {
		elems = append(elems, textElement{Kind: "text", Record: r})
	}
	for _, s := range states {
		switch s.Source {
		case SourceAbsent:
			continue
		case SourceRefused:
			warnings = append(warnings, "preset "+s.Preset.Name+" is refused — "+oneLine(s.Reason))
			continue
		}
		el := presetElement{Kind: "preset", Name: s.Preset.Name, Grants: s.Preset.Grants, Source: s.Source, InForce: s.InForce, Repo: real}
		if a := s.Record; a != nil {
			el.By, el.Host, el.UID, el.TTY, el.At, el.Until = a.By, a.Host, &a.UID, a.TTY, a.At, a.Until
		}
		elems = append(elems, el)
	}
	return elems, append(warnings, settings...), nil
}

// Grant is what authorizes `crew merge --policy <name>`: a preset in force
// that grants merge, or a legacy free-text record. Provenance is unescaped;
// the caller sanitizes it for its output.
type Grant struct {
	Name       string
	Preset     bool
	Provenance string
}

// missingError is ResolveMerge's refusal when neither a preset nor a free-text
// record names the policy.
type missingError struct{ name string }

func (e missingError) Error() string {
	return "no standing policy or preset '" + e.name + "' in this repo"
}

func (e missingError) Unwrap() error { return ErrMissing }

// ResolveMerge is the grant `crew merge --policy name` runs under in common's
// repo, and the settings problems to report. A preset that has any state but
// absent decides alone; only an absent or non-catalog name falls back to a
// free-text record of that name.
func ResolveMerge(common, name string, o Options) (Grant, []string, error) {
	var warnings []string
	var defsErr error
	if p, ok := LookupPreset(name); ok {
		defs := &defaultSet{read: o.Defaults}
		s, err := resolvePreset(common, p, o, defs)
		if err != nil {
			return Grant{}, nil, err
		}
		warnings, defsErr = defs.warnings, defs.err
		switch s.Source {
		case SourceAttached, SourceDefault:
			if !slices.Contains(p.Grants, "merge") {
				return Grant{}, warnings, fmt.Errorf("preset %s does not grant merge", p.Name)
			}
			return Grant{Name: p.Name, Preset: true, Provenance: presetProvenance(s)}, warnings, nil
		case SourceDetached:
			return Grant{}, warnings, fmt.Errorf("preset %s is detached in this repo", p.Name)
		case SourceExpired:
			if defsErr != nil {
				return Grant{}, warnings, fmt.Errorf("preset %s expired at %s, and the owner's defaults could not be read — %s", p.Name, s.Record.Until, oneLine(defsErr.Error()))
			}
			return Grant{}, warnings, fmt.Errorf("preset %s expired at %s", p.Name, s.Record.Until)
		case SourceRefused:
			return Grant{}, warnings, fmt.Errorf("preset %s is refused — %s", p.Name, oneLine(s.Reason))
		}
	}
	r, err := Load(common, name, o)
	switch {
	case errors.Is(err, ErrMissing) && defsErr != nil:
		return Grant{}, warnings, fmt.Errorf("preset %s is not attached, and the owner's defaults could not be read — %s", name, oneLine(defsErr.Error()))
	case errors.Is(err, ErrMissing):
		return Grant{}, warnings, missingError{name}
	case err != nil:
		return Grant{}, warnings, err
	}
	return Grant{
		Name:       name,
		Provenance: fmt.Sprintf("free-text '%s' (legacy) set by %s@%s at %s: \"%s\"", r.Name, r.By, r.Host, r.At, r.Text),
	}, warnings, nil
}

func presetProvenance(s PresetState) string {
	grants := "; grants " + strings.Join(s.Preset.Grants, ", ")
	a := s.Record
	if a == nil {
		return "preset '" + s.Preset.Name + "' on by default (owner settings)" + grants
	}
	prov := "preset '" + s.Preset.Name + "' attached by " + a.By + "@" + a.Host + " at " + a.At
	if a.Until != "" {
		prov += ", until " + a.Until
	}
	return prov + grants
}

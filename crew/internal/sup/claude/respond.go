package claude

import (
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func (e *engine) Respond(r *event.Request, d event.Decision) error {
	if r == nil {
		return errors.New("claude: nil request")
	}
	payload, note, err := permissionResult(r, d)
	if err != nil {
		return err
	}
	if note != "" {
		e.note("respond_note", map[string]string{"note": note, "request_id": r.ID})
	}
	return e.writeFrame(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": r.ID,
			"response":   payload,
		},
	})
}

// AppliedVerdict is the verdict Respond applies for d: an allow_session with
// no safe rule scope goes out as allow_once.
func (e *engine) AppliedVerdict(r *event.Request, d event.Decision) event.Verdict {
	if d.Verdict != "allow_session" {
		return d.Verdict
	}
	if _, ok := ruleContent(r); !ok {
		return "allow_once"
	}
	return d.Verdict
}

// PermissionResult is the can_use_tool reply (SDK PermissionResult) for a decision.
func PermissionResult(r *event.Request, d event.Decision) (map[string]any, error) {
	res, _, err := permissionResult(r, d)
	return res, err
}

// permissionResult also returns a note when it downgraded allow_session to
// allow_once because no safe rule scope could be derived.
func permissionResult(r *event.Request, d event.Decision) (map[string]any, string, error) {
	switch d.Verdict {
	case "deny":
		return map[string]any{"behavior": "deny", "message": d.Reason}, "", nil
	case "allow_once":
		return allow(r.Input), "", nil
	case "allow_session":
		res := allow(r.Input)
		rule := map[string]any{"toolName": r.Tool}
		content, ok := ruleContent(r)
		if !ok {
			return res, "allow_session downgraded to allow_once: no rule scope for tool " + r.Tool, nil
		}
		if content != "" {
			rule["ruleContent"] = content
		}
		res["updatedPermissions"] = []any{map[string]any{
			"type":        "addRules",
			"rules":       []any{rule},
			"behavior":    "allow",
			"destination": "session",
		}}
		return res, "", nil
	case "answer":
		in := map[string]json.RawMessage{}
		if len(r.Input) > 0 {
			if err := json.Unmarshal(r.Input, &in); err != nil {
				return nil, "", err
			}
		}
		answers, err := json.Marshal(d.Answers)
		if err != nil {
			return nil, "", err
		}
		in["answers"] = answers
		return map[string]any{"behavior": "allow", "updatedInput": in}, "", nil
	}
	return nil, "", errors.New("claude: unknown verdict " + string(d.Verdict))
}

func allow(input json.RawMessage) map[string]any {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	return map[string]any{"behavior": "allow", "updatedInput": input}
}

// ruleContent scopes a session rule: WebFetch to the domain, file tools to the
// target's resolved directory. MCP tools are allowed per tool, the claude
// convention. Bash gets no rule: a first-word key grants arbitrary bash once
// the word is an interpreter or wrapper. ok is false when no scope can be
// derived, so the caller must not widen the grant to the whole tool.
func ruleContent(r *event.Request) (content string, ok bool) {
	switch {
	case r.Tool == "WebFetch":
		host := r.Detail.Domain
		if host == "" {
			if u, err := url.Parse(r.Detail.URL); err == nil {
				host = u.Hostname()
			}
		}
		// A wildcard or other glob byte would widen the grant past one domain.
		if host = strings.ToLower(host); domainName.MatchString(host) {
			return "domain:" + host, true
		}
	case fileTools[r.Tool]:
		p := r.Detail.Path
		// filepath.Dir cleans, so a ".." element would be collapsed lexically
		// past a symlink; refuse it instead.
		if !filepath.IsAbs(p) || slices.Contains(strings.Split(p, "/"), "..") {
			break
		}
		// A grant through a symlinked dir is judged on its target but would be
		// matched on the link, so lexical and resolved dirs must agree. claude
		// reads "/x/**" as project-relative; "//x/**" is absolute. A root,
		// glob-bearing or backslash-bearing dir would widen the grant.
		d := filepath.Dir(p)
		rd, err := filepath.EvalSymlinks(d)
		if err != nil || rd != d || rd == "/" || strings.ContainsAny(rd, `\*?[]{}`) {
			break
		}
		return "/" + rd + "/**", true
	case strings.HasPrefix(r.Tool, "mcp__"):
		return "", true
	}
	return "", false
}

var domainName = regexp.MustCompile(`^[a-z0-9.-]+$`)

var fileTools = map[string]bool{
	"Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true, "Read": true,
}

// Package clef is `crew triage small`: ask Clef 2, the small local decision
// model on halo, whether an open issue is small and mechanical. The question
// wording, the request shape, the issue text (title, body cut at 6000
// characters, sorted labels) and the 0.52 threshold are the ones its
// evaluation measured; the 48/49 precision of a "true" holds only for them.
// The gate is one-sided: "true" is advisory, anything else leaves the issue to
// the dispatcher's own judgement, so a missing or failing Clef never blocks.
package clef

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh"
)

// Usage is the one-line signature.
const Usage = "usage: crew triage small <issue> [--repo owner/name]"

const (
	DefaultURL     = "http://127.0.0.1:13320"
	DefaultTimeout = 90 * time.Second // covers the engine's ~28 s cold start

	// Threshold is the dev-split cut on the "true" probability.
	Threshold = 0.52

	bodyRunes = 6000
	question  = "small_mechanical"
	wording   = "Is this a small, mechanical change that a careful engineer could finish in under an hour from the issue text alone, with no design decision left open and no investigation needed?"
	maxReply  = 1 << 20
)

// Exit codes: the verdict, so a caller can branch without parsing the line.
const (
	ExitTrue        = 0
	ExitFalse       = 1
	ExitUsage       = 2
	ExitUnavailable = 3
)

// Settings is the endpoint and how long to wait for an answer.
type Settings struct {
	URL     string
	Timeout time.Duration
}

// Request is `crew triage small`'s argv.
type Request struct {
	Issue string
	Repo  string // empty: the working directory's repository
}

// Options holds the seams.
type Options struct {
	GH       gh.Client
	Settings Settings
}

type issueView struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// Run prints one line, `small: true|false|unavailable score=<p> threshold=<t>
// [reason=<token>]`, and returns the verdict's exit code. The score is left
// out when there is none.
func Run(ctx context.Context, req Request, stdout, stderr io.Writer, o Options) int {
	n, err := strconv.Atoi(req.Issue)
	if err != nil || n <= 0 {
		_, _ = fmt.Fprintln(stderr, Usage)
		return ExitUsage
	}
	score, reason := ask(ctx, req, n, o)
	if reason != "" {
		_, _ = fmt.Fprintf(stdout, "small: unavailable threshold=%.2f reason=%s\n", Threshold, reason)
		return ExitUnavailable
	}
	verdict, code := "false", ExitFalse
	if score >= Threshold {
		verdict, code = "true", ExitTrue
	}
	_, _ = fmt.Fprintf(stdout, "small: %s score=%.4f threshold=%.2f\n", verdict, score, Threshold)
	return code
}

// ask returns Clef's "true" probability, or a one-word reason it has none.
func ask(ctx context.Context, req Request, n int, o Options) (float64, string) {
	args := []string{"issue", "view", strconv.Itoa(n), "--json", "title,body,labels"}
	if req.Repo != "" {
		args = append(args, "--repo", req.Repo)
	}
	out, err := o.GH.Run(ctx, args...)
	if err != nil {
		return 0, "issue-unreadable"
	}
	var iss issueView
	if err := json.Unmarshal([]byte(out), &iss); err != nil {
		return 0, "issue-unreadable"
	}

	labels := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		labels = append(labels, l.Name)
	}
	slices.Sort(labels)
	body, err := json.Marshal(map[string]any{
		"model": "clef-2",
		"state": map[string]any{"title": iss.Title, "body": truncate(iss.Body, bodyRunes), "labels": labels},
		"questions": map[string]any{
			question: map[string]string{"type": "noul", "instructions": wording},
		},
	})
	if err != nil {
		return 0, "malformed"
	}

	ctx, cancel := context.WithTimeout(ctx, o.Settings.Timeout)
	defer cancel()
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(o.Settings.URL, "/")+"/v1/systemone", bytes.NewReader(body))
	if err != nil {
		return 0, "bad-url"
	}
	hreq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			return 0, "timeout"
		}
		return 0, "connect"
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, "http-" + strconv.Itoa(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return 0, "timeout"
		}
		return 0, "malformed"
	}
	return parse(raw)
}

// parse reads the noul answer: a probability in [0, 1].
func parse(raw []byte) (float64, string) {
	var reply struct {
		Answers map[string]struct {
			Type string   `json:"type"`
			Noul *float64 `json:"noul"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return 0, "malformed"
	}
	a, ok := reply.Answers[question]
	if !ok || a.Type != "noul" || a.Noul == nil || *a.Noul < 0 || *a.Noul > 1 {
		return 0, "malformed"
	}
	return *a.Noul, ""
}

// truncate keeps the first max characters, as the evaluation's body[:6000].
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}

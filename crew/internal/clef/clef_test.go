package clef

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
)

const issueJSON = `{"title":"Fix typo","body":"s/teh/the/ in README","labels":[{"name":"docs"},{"name":"bug"}]}`

func reply(noul string) string {
	return `{"model":"clef-2","answers":{"small_mechanical":{"type":"noul","noul":` + noul + `}}}`
}

func run(t *testing.T, srv string, timeout time.Duration, gh *ghtest.Fake) (string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(context.Background(), Request{Issue: "7", Repo: "o/n"}, &out, &errb, Options{GH: gh, Settings: Settings{URL: srv, Timeout: timeout}})
	return strings.TrimSpace(out.String()), code
}

func okGH() *ghtest.Fake {
	return &ghtest.Fake{Out: map[string]string{"issue view 7 --json title,body,labels --repo o/n": issueJSON}}
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func TestVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name, body, line string
		code             int
	}{
		{"true", reply("0.9712"), "small: true score=0.9712 threshold=0.52", ExitTrue},
		{"false", reply("0.3"), "small: false score=0.3000 threshold=0.52", ExitFalse},
		{"at threshold", reply("0.52"), "small: true score=0.5200 threshold=0.52", ExitTrue},
		{"below threshold", reply("0.51"), "small: false score=0.5100 threshold=0.52", ExitFalse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) })
			line, code := run(t, url, time.Second, okGH())
			if line != tc.line || code != tc.code {
				t.Errorf("got %q (%d), want %q (%d)", line, code, tc.line, tc.code)
			}
		})
	}
}

func TestRequestShape(t *testing.T) {
	long := strings.Repeat("é", bodyRunes+10)
	g := &ghtest.Fake{Out: map[string]string{"issue view 7 --json title,body,labels --repo o/n": `{"title":"T","body":"` + long + `","labels":[{"name":"z"},{"name":"a"}]}`}}
	var got struct {
		Model string `json:"model"`
		State struct {
			Title  string   `json:"title"`
			Body   string   `json:"body"`
			Labels []string `json:"labels"`
		} `json:"state"`
		Questions map[string]map[string]string `json:"questions"`
	}
	var path, ctype string
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		path, ctype = r.URL.Path, r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(reply("0.9")))
	})
	if _, code := run(t, url, time.Second, g); code != ExitTrue {
		t.Fatalf("code %d", code)
	}
	q := got.Questions["small_mechanical"]
	switch {
	case path != "/v1/systemone" || ctype != "application/json":
		t.Errorf("path %q type %q", path, ctype)
	case got.Model != "clef-2" || got.State.Title != "T":
		t.Errorf("model/title %+v", got)
	case q["type"] != "noul" || q["instructions"] != wording || len(got.Questions) != 1:
		t.Errorf("questions %+v", got.Questions)
	case len([]rune(got.State.Body)) != bodyRunes:
		t.Errorf("body runes %d, want %d", len([]rune(got.State.Body)), bodyRunes)
	case strings.Join(got.State.Labels, ",") != "a,z":
		t.Errorf("labels %v", got.State.Labels)
	}
}

func TestUnavailable(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	release := make(chan struct{})
	slow := serve(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	status := func(code int) string {
		return serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
	}
	body := func(s string) string {
		return serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(s)) })
	}
	badGH := &ghtest.Fake{Func: func([]string) (string, error) { return "", errors.New("gh: not found") }}
	for _, tc := range []struct {
		name, url, reason string
		gh                *ghtest.Fake
	}{
		{"refused", closedURL, "connect", okGH()},
		{"timeout", slow, "timeout", okGH()},
		{"http 503", status(503), "http-503", okGH()},
		{"not json", body("nope"), "malformed", okGH()},
		{"no answer", body(`{"answers":{}}`), "malformed", okGH()},
		{"wrong type", body(`{"answers":{"small_mechanical":{"type":"choice","choice":"x"}}}`), "malformed", okGH()},
		{"noul missing", body(`{"answers":{"small_mechanical":{"type":"noul"}}}`), "malformed", okGH()},
		{"noul string", body(`{"answers":{"small_mechanical":{"type":"noul","noul":"0.9"}}}`), "malformed", okGH()},
		{"out of range", body(reply("1.5")), "malformed", okGH()},
		{"issue unreadable", closedURL, "issue-unreadable", badGH},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line, code := run(t, tc.url, 200*time.Millisecond, tc.gh)
			want := "small: unavailable threshold=0.52 reason=" + tc.reason
			if line != want || code != ExitUnavailable {
				t.Errorf("got %q (%d), want %q (%d)", line, code, want, ExitUnavailable)
			}
		})
	}
}

func TestBadIssue(t *testing.T) {
	for _, issue := range []string{"", "x", "0", "-1"} {
		var out, errb bytes.Buffer
		code := Run(context.Background(), Request{Issue: issue}, &out, &errb, Options{})
		if code != ExitUsage || out.Len() != 0 || strings.TrimSpace(errb.String()) != Usage {
			t.Errorf("%q: code %d out %q err %q", issue, code, out.String(), errb.String())
		}
	}
}

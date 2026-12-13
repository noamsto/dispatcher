package rate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/jqrun"
)

func TestRecordsProtocol(t *testing.T) {
	events := []string{
		`{"ts":1000,"crew_id":"c1","kind":"dispatch","branch":"b-light","engine":"claude","model":"sonnet","tier":"standard","effort":"medium","protocol":"light","title":"t"}`,
		`{"ts":1000,"crew_id":"c1","kind":"dispatch","branch":"b-full","engine":"claude","model":"sonnet","tier":"standard","effort":"medium","protocol":"full","title":"t"}`,
		`{"ts":1000,"crew_id":"c1","kind":"dispatch","branch":"b-absent","engine":"claude","model":"sonnet","tier":"standard","effort":"medium","title":"t"}`,
	}
	raws, err := decodeAll(strings.NewReader(strings.Join(events, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]any{"repo": "acme/widgets", "costmap": map[string]any{}}
	scan := readTestdata(t, "records_scan.jq")

	gotAny, err := jqrun.RunAny(recordsProgram, raws, 1700000000.5, vars)
	if err != nil {
		t.Fatalf("records.jq error: %v", err)
	}
	wantAny, err := jqrun.RunAny(scan, raws, 1700000000.5, vars)
	if err != nil {
		t.Fatalf("records_scan.jq error: %v", err)
	}
	if !reflect.DeepEqual(gotAny, wantAny) {
		t.Fatalf("records.jq and records_scan.jq differ:\nindex: %v\nscan:  %v", gotAny, wantAny)
	}

	byBranch := map[string]map[string]any{}
	for _, rec := range gotAny.([]any) {
		m := rec.(map[string]any)
		byBranch[m["branch"].(string)] = m
	}
	if got := byBranch["b-light"]["protocol"]; got != "light" {
		t.Errorf("b-light protocol = %v, want light", got)
	}
	if got := byBranch["b-full"]["protocol"]; got != "full" {
		t.Errorf("b-full protocol = %v, want full", got)
	}
	if v, ok := byBranch["b-absent"]["protocol"]; ok {
		t.Errorf("b-absent unexpectedly carries protocol = %v", v)
	}

	f := newSweepFixture(t)
	for _, ev := range events {
		f.event(ev)
	}
	f.status("worker:b-light", 1500, "done")
	f.status("worker:b-full", 1500, "done")
	f.status("worker:b-absent", 1500, "done")
	f.sweep()

	if got := f.row("b-light")["protocol"]; got != "light" {
		t.Errorf("sweep b-light protocol = %v, want light", got)
	}
	if got := f.row("b-full")["protocol"]; got != "full" {
		t.Errorf("sweep b-full protocol = %v, want full", got)
	}
	if v, ok := f.row("b-absent")["protocol"]; ok {
		t.Errorf("sweep b-absent unexpectedly carries protocol = %v", v)
	}

	before := len(f.rows())
	f.sweep()
	if after := len(f.rows()); after != before {
		t.Errorf("second sweep appended %d rows, want none", after-before)
	}
}

func withProtocol(row, protocol string) string {
	if protocol == "" {
		return row
	}
	return strings.Replace(row, "{", fmt.Sprintf(`{"protocol":%q,`, protocol), 1)
}

func TestReportProtocol(t *testing.T) {
	store := storeOf(
		withCohort(withProtocol(armRow("l1", "provided", "", ""), "light"), "plan=provided,spec_clean=true,profile=none"),
		withCohort(withProtocol(armRow("l2", "provided", "", ""), "light"), "plan=provided,spec_clean=true,profile=none"),
		withCohort(withProtocol(armRow("f1", "provided", "", ""), "full"), "plan=provided,spec_clean=true,profile=none"),
		withCohort(withProtocol(armRow("f2", "provided", "", `"pr_state":"CLOSED","merged":false`), "full"), "plan=provided,spec_clean=true,profile=none"),
		withCohort(armRow("u1", "provided", "", ""), "plan=provided,spec_clean=true,profile=none"),
	)

	out := reportOut(t, store, Request{})
	header := strings.Fields(strings.Split(out, "\n")[0])
	if !slices.Equal(header[:5], []string{"engine", "model", "tier", "protocol", "n"}) {
		t.Fatalf("header[:5] = %v, want [engine model tier protocol n]\n%s", header[:5], out)
	}
	for proto, wantN := range map[string]string{
		"full":    "2!",
		"light":   "2!",
		"unknown": "1!",
	} {
		fields := strings.Fields(lineWithPrefix(t, out, "claude  sonnet  standard  "+proto))
		if fields[3] != proto || fields[4] != wantN {
			t.Errorf("protocol %s row = %v, want protocol=%s n=%s", proto, fields, proto, wantN)
		}
	}

	armsIdx := strings.Index(out, "Plan arms (")
	if armsIdx < 0 {
		t.Fatalf("no plan-arm section:\n%s", out)
	}
	armsTail := out[armsIdx:]
	armsLines := strings.Split(armsTail, "\n")
	if len(armsLines) < 2 {
		t.Fatalf("malformed plan-arm section:\n%s", armsTail)
	}
	armsHeader := strings.Fields(armsLines[1])
	if !slices.Equal(armsHeader[:6], []string{"engine", "model", "tier", "protocol", "plan", "arm"}) {
		t.Fatalf("plan arms header[:6] = %v, want [engine model tier protocol plan arm]\n%s", armsHeader[:6], armsTail)
	}
	for proto, wantN := range map[string]string{
		"full":    "2!",
		"light":   "2!",
		"unknown": "1!",
	} {
		fields := strings.Fields(lineWithPrefix(t, armsTail, "claude  sonnet  standard  "+proto))
		if fields[3] != proto || fields[4] != "provided" || fields[5] != wantN {
			t.Errorf("plan arm %s row = %v, want protocol=%s arm=provided n=%s", proto, fields, proto, wantN)
		}
	}

	groups := decodeGroups(t, reportOut(t, store, Request{JSON: true}))
	if len(groups) != 3 {
		t.Fatalf("json groups = %d, want 3:\n%v", len(groups), groups)
	}
	wantProtos := []struct {
		proto string
		n     float64
	}{
		{"full", 2},
		{"light", 2},
		{"unknown", 1},
	}
	for i, w := range wantProtos {
		if groups[i]["protocol"] != w.proto || valueOf(groups[i]["n"]) != w.n {
			t.Errorf("group[%d] protocol=%v n=%v, want protocol=%s n=%v", i, groups[i]["protocol"], groups[i]["n"], w.proto, w.n)
		}
	}

	cohortOut := reportOut(t, store, Request{Cohort: true})
	cohortHeader := strings.Fields(strings.Split(cohortOut, "\n")[0])
	if !slices.Equal(cohortHeader[:6], []string{"engine", "model", "tier", "protocol", "cohort", "n"}) {
		t.Fatalf("cohort header[:6] = %v, want [engine model tier protocol cohort n]\n%s", cohortHeader[:6], cohortOut)
	}
	fullCohortLine := lineWithPrefix(t, cohortOut, "claude  sonnet  standard  full")
	if fields := strings.Fields(fullCohortLine); fields[3] != "full" || fields[4] != "plan=provided,spec_clean=true,profile=none" || fields[5] != "2!" {
		t.Errorf("cohort full row = %v", fields)
	}

	cohortGroups := decodeGroups(t, reportOut(t, store, Request{JSON: true, Cohort: true}))
	if len(cohortGroups) != 3 {
		t.Fatalf("cohort json groups = %d, want 3", len(cohortGroups))
	}
	if cohortGroups[0]["protocol"] != "full" || cohortGroups[0]["cohort"] != "plan=provided,spec_clean=true,profile=none" {
		t.Errorf("cohort json group[0] = %v", cohortGroups[0])
	}
}

func TestAdviseProtocol(t *testing.T) {
	var rows []string
	for i := range 3 {
		rows = append(rows, withProtocol(advRow("acme/widgets", fmt.Sprintf("w-light-%d", i), "sonnet", 5), "light"))
		rows = append(rows, withProtocol(advRow("acme/widgets", fmt.Sprintf("w-full-%d", i), "sonnet", 5), "full"))
	}
	rows = append(rows, advRow("other/repo", "o-absent-0", "sonnet", 5))
	store := storeOf(rows...)

	out, errb, code := runAdvise(t, store, Request{Advise: true, Args: []string{"claude", "standard"}})
	if code != 0 || errb != "" {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	if !strings.Contains(out, "repo n=6 merge 100% (6 of 6 settled)") {
		t.Errorf("expected folded repo n=6, got:\n%s", out)
	}
	if !strings.Contains(out, "| pooled n=7 merge 100% (7 of 7 settled)") {
		t.Errorf("expected folded pooled n=7, got:\n%s", out)
	}
	if strings.Contains(out, "Anecdotes") {
		t.Errorf("mixed light+full runs were split into anecdotes:\n%s", out)
	}

	jsonOut, errb, code := runAdvise(t, store, Request{Advise: true, JSON: true, Args: []string{"claude", "standard"}})
	if code != 0 || errb != "" {
		t.Fatalf("json exit %d, stderr %q", code, errb)
	}
	var got struct {
		Models []struct {
			Model  string
			Class  string
			Repo   map[string]any
			Pooled map[string]any
		}
	}
	if err := json.Unmarshal([]byte(jsonOut), &got); err != nil {
		t.Fatalf("%v in %q", err, jsonOut)
	}
	if len(got.Models) != 1 || got.Models[0].Model != "sonnet" {
		t.Fatalf("models = %+v, want single sonnet group", got.Models)
	}
	if got.Models[0].Class != "measured" {
		t.Errorf("class = %q, want measured", got.Models[0].Class)
	}
	if valueOf(got.Models[0].Repo["n"]) != 6 || valueOf(got.Models[0].Pooled["n"]) != 7 {
		t.Errorf("repo n=%v pooled n=%v, want 6 and 7", got.Models[0].Repo["n"], got.Models[0].Pooled["n"])
	}
	if v, has := got.Models[0].Pooled["protocol"]; has {
		t.Errorf("advise pooled group unexpectedly carries protocol = %v", v)
	}
}

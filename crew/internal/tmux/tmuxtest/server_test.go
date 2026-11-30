package tmuxtest

import "testing"

func TestServerExpandsPanePIDAndCrewSup(t *testing.T) {
	s := &Server{Windows: []Window{{
		ID:   "@1",
		Opts: map[string]string{"@crew_sup": "window-level"},
		Panes: []Pane{
			{ID: "%1", Command: "crew", PID: 4242, Opts: map[string]string{"@crew_sup": "/s/sup.json"}},
			{ID: "%2", Command: "claude", PID: 77, Opts: map[string]string{}},
		},
	}}}
	got, err := s.Run([]string{"list-panes", "-a", "-F", "#{pane_current_command}\t#{pane_pid}\t#{@crew_sup}"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "crew\t4242\t/s/sup.json\nclaude\t77\twindow-level"; got != want {
		t.Errorf("list-panes = %q, want %q", got, want)
	}
}

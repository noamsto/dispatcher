package sender

import (
	"strings"
	"testing"
)

func TestSuper(t *testing.T) {
	super := map[string]string{"CREW_SUPER": "h1"}
	superPane := pane("100", "", "super", "", "@1", "%1")
	superPaneCrew := pane("100", "", "super", "c1", "@1", "%1")
	lead := pane("100", "feat/x", "", "c1", "@1", "%1")
	stampedLead := pane("100", "feat/x", "lead", "c1", "@1", "%1")
	daemonTree := map[int]int{self: 300, 300: 100, 100: 1}
	const notSuper = ", not the super agent's (@crew_role super)"

	tests := []struct {
		name string
		f    fixture
		want string
	}{
		{"outside every pane", fixture{env: super}, ""},
		{"under an unstamped pane", fixture{env: super, panes: pane("100", "", "", "", "@1", "%1")}, ""},
		{"in the super pane", fixture{env: super, panes: superPane}, ""},
		{"in the super pane with a crew stamp", fixture{env: super, panes: superPaneCrew}, ""},
		{"reparented daemon", fixture{env: super, tree: map[int]int{self: 1},
			panes: superPane + pane("400", "feat/x", "lead", "c1", "@2", "%2")}, ""},
		{"daemon while its follow lives", fixture{env: super, tree: daemonTree, panes: superPane}, ""},

		{"daemon under a lead pane", fixture{env: super, tree: daemonTree, panes: stampedLead},
			"this pane is stamped as the lead of feat/x" + notSuper},
		{"lead pane", fixture{env: super, panes: lead}, "this pane is stamped as the lead of feat/x" + notSuper},
		{"role pane", fixture{env: super, panes: pane("100", "feat/x", "reviewer", "c1", "@1", "%1")},
			"this pane is stamped as role:feat/x:reviewer" + notSuper},
		{"overseer pane", fixture{env: super, panes: pane("100", "", "overseer", "", "@1", "%1")},
			"this pane is stamped as the overseer's (@crew_role overseer)" + notSuper},
		{"unknown role pane", fixture{env: super, panes: pane("100", "", "dispatcher", "", "@1", "%1")},
			"this pane is stamped @crew_role dispatcher" + notSuper},
		{"super role with a branch", fixture{env: super, panes: pane("100", "feat/x", "super", "c1", "@1", "%1")},
			"this pane is stamped as role:feat/x:super" + notSuper},
		{"crew stamp only", fixture{env: super, panes: pane("100", "", "", "c1", "@1", "%1")},
			"this pane's window is stamped for crew c1" + notSuper},

		{"worker id", fixture{env: map[string]string{"CREW_SUPER": "h1", "CREW_WORKER_ID": "worker:feat/x#s1-2"}},
			"this is a worker or role session (CREW_WORKER_ID or CREW_ROLE_ID is set) and only the super agent session"},
		{"role id", fixture{env: map[string]string{"CREW_SUPER": "h1", "CREW_ROLE_ID": "role:feat/x:reviewer"}},
			"this is a worker or role session (CREW_WORKER_ID or CREW_ROLE_ID is set) and only the super agent session"},
		{"another host", fixture{env: map[string]string{"CREW_SUPER": "h2"}}, "CREW_SUPER is h2, not this host's name h1; " + superRuleText},
		{"also the overseer", fixture{env: map[string]string{"CREW_SUPER": "h1", "CREW_OVERSEER": "h1"}},
			"CREW_SUPER and CREW_OVERSEER are both set; a session is the super agent or the overseer, never both"},
		{"plain dispatcher", fixture{}, superRuleText},
		{"self error", fixture{env: super, selfErr: true}, "this host's name cannot be read (boom), so no session passes as the super agent"},
		{"no self probe", fixture{env: super, noSelf: true}, "this host's name cannot be read (no host-name probe)"},
		{"tmux read error", fixture{env: super, panesErr: true}, superProbe},
		{"no tmux", fixture{env: super, noPanes: true}, superProbe},
		{"no ancestry", fixture{env: super, noParent: true}, superProbe},
		{"walk cut short", fixture{env: super, tree: map[int]int{self: 200}}, superProbe},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Super(t.Context(), tt.f.probes())
			if tt.want == "" {
				if got != "" {
					t.Fatalf("Super = %q, want pass", got)
				}
				return
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("Super = %q, want it to contain %q", got, tt.want)
			}
		})
	}
	t.Run("no env", func(t *testing.T) {
		p := fixture{env: super}.probes()
		p.Getenv = nil
		want := "the session env cannot be read, and " + superRuleText
		if got := Super(t.Context(), p); got != want {
			t.Fatalf("Super = %q, want %q", got, want)
		}
	})
}

const (
	superRuleText = "only the super agent session (CREW_SUPER set to this host's name) reads the federated fleet view"
	superProbe    = "the pane stamps cannot be read (tmux list-panes or the process ancestry failed), and only a session outside every crew pane or in the super agent's pane passes"
)

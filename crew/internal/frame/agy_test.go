package frame

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func agyFixture(t *testing.T, name string) (plain, colored string) {
	t.Helper()
	read := func(file string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "agy", file))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(string(b), "\n")
	}
	return read(name + ".txt"), read(name + ".color.txt")
}

type agyWant struct {
	idle   bool
	text   string
	live   bool
	dialog bool
	quota  bool
}

func checkAgy(t *testing.T, plain, colored string, want agyWant) {
	t.Helper()
	if got := AgyIdleBox(plain, colored); got != want.idle {
		t.Errorf("AgyIdleBox = %v, want %v", got, want.idle)
	}
	if got := AgyBoxText(plain, colored); got != want.text {
		t.Errorf("AgyBoxText = %q, want %q", got, want.text)
	}
	if got := AgyLiveTurn(plain); got != want.live {
		t.Errorf("AgyLiveTurn = %v, want %v", got, want.live)
	}
	if got := AgyDialog(plain); got != want.dialog {
		t.Errorf("AgyDialog = %v, want %v", got, want.dialog)
	}
	if got := AgyQuotaFrame(plain); got != want.quota {
		t.Errorf("AgyQuotaFrame = %v, want %v", got, want.quota)
	}
}

func TestAgyFrames(t *testing.T) {
	cases := []struct {
		name string
		// coloredBoth passes the colored twin as both arguments, as the nudge
		// test fake does.
		coloredBoth bool
		want        agyWant
	}{
		{name: "idle_fresh", want: agyWant{idle: true}},
		{name: "idle_after_turn", want: agyWant{idle: true}},
		{name: "idle_novim", want: agyWant{idle: true}},
		{name: "typed_inbox", want: agyWant{idle: true, text: `crewinbox"$CREW_WORKER_ID"`}},
		{name: "typed_other", want: agyWant{idle: true, text: "hellothere"}},
		{name: "quota", want: agyWant{idle: true, quota: true}},
		{name: "busy", want: agyWant{live: true}},
		{name: "trust_dialog", want: agyWant{dialog: true}},
		{name: "idle_normal", want: agyWant{}},
		{name: "idle_fresh", coloredBoth: true, want: agyWant{idle: true}},
		{name: "typed_inbox", coloredBoth: true, want: agyWant{idle: true, text: `crewinbox"$CREW_WORKER_ID"`}},
		{name: "typed_other", coloredBoth: true, want: agyWant{idle: true, text: "hellothere"}},
		{name: "busy", coloredBoth: true, want: agyWant{live: true}},
	}
	for _, tc := range cases {
		label := tc.name
		if tc.coloredBoth {
			label += "/colored_both"
		}
		t.Run(label, func(t *testing.T) {
			plain, colored := agyFixture(t, tc.name)
			if tc.coloredBoth {
				plain = colored
			}
			checkAgy(t, plain, colored, tc.want)
		})
	}
}

func TestAgyPermissionDialog(t *testing.T) {
	plain, colored := agyFixture(t, "permission_dialog")
	if !AgyDialog(plain) {
		t.Error("AgyDialog(permission_dialog) = false, want true")
	}
	if AgyIdleBox(plain, colored) {
		t.Error("AgyIdleBox(permission_dialog) = true, want false")
	}
}

func TestAgyBoxTextWithoutColorFailsClosed(t *testing.T) {
	plain, _ := agyFixture(t, "idle_fresh")
	if got := AgyBoxText(plain, ""); got == "" {
		t.Error(`AgyBoxText(idle_fresh, "") = "", want the placeholder read as input`)
	}
}

func TestAgyEdgeFrames(t *testing.T) {
	rule := strings.Repeat("─", 40)
	cases := []struct {
		name  string
		frame string
	}{
		{"empty", ""},
		{"one_rule", "transcript\n" + rule + "\n>\n-- INSERT -- ? for shortcuts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkAgy(t, tc.frame, tc.frame, agyWant{})
		})
	}
}

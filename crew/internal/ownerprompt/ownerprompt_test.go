package ownerprompt

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/tmux"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

const listClients = "list-clients -F #{client_name}\t#{client_activity}\t#{client_control_mode}"

func clients(out string) *tmuxtest.Fake {
	return &tmuxtest.Fake{Out: map[string]string{listClients: out}}
}

func recorder(err error) (*[][]string, func(context.Context, ...string) error) {
	var got [][]string
	return &got, func(_ context.Context, args ...string) error {
		got = append(got, args)
		return err
	}
}

func TestOpenPicksNewestNonControlClient(t *testing.T) {
	got, start := recorder(nil)
	o := Options{
		Tmux:  clients("/dev/pts/1\t100\t0\n/dev/pts/2\t300\t1\n/dev/pts/3\t200\t0"),
		Start: start,
	}
	client, err := Open(context.Background(), o, Prompt{Title: "t", Dir: "/d", Argv: []string{"crew"}})
	if err != nil {
		t.Fatal(err)
	}
	if client != "/dev/pts/3" {
		t.Fatalf("client = %q, want /dev/pts/3", client)
	}
	if len(*got) != 1 || (*got)[0][2] != "/dev/pts/3" {
		t.Fatalf("Start calls = %q", *got)
	}
}

func TestOpenPopupArgs(t *testing.T) {
	got, start := recorder(nil)
	o := Options{Tmux: clients("c1\t1\t0"), Start: start}
	argv := []string{"/bin/crew", "cleanup", "--repo", "/a b/it's"}
	if _, err := Open(context.Background(), o, Prompt{Title: "crew cleanup", Dir: "/repo", Argv: argv}); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("Start calls = %q", *got)
	}
	args := (*got)[0]
	head := []string{
		"display-popup", "-c", "c1", "-E", "-T", "crew cleanup", "-d", "/repo",
		"-w", "90%", "-h", "90%", "sh", "-c",
	}
	if !slices.Equal(args[:len(head)], head) {
		t.Fatalf("head = %q, want %q", args[:len(head)], head)
	}
	rest := args[len(head):]
	if len(rest) != 2+len(argv) || rest[1] != "sh" {
		t.Fatalf("rest = %q", rest)
	}
	const script = `sleep 1; if [ -t 0 ]; then s=$(stty -g); stty -icanon min 0 time 0; cat >/dev/null; stty "$s"; fi; ` +
		`printf 'press Enter to start '; while :; do read -r l || exit 1; [ -z "$l" ] && break; done; ` +
		`"$@"; printf '\n[press Enter to close] '; read -r _`
	if rest[0] != script {
		t.Fatalf("script = %q, want %q", rest[0], script)
	}
	if !slices.Equal(rest[2:], argv) {
		t.Fatalf("argv = %q, want %q", rest[2:], argv)
	}
}

func TestOpenEscapesTmuxFormats(t *testing.T) {
	got, start := recorder(nil)
	o := Options{Tmux: clients("c1\t1\t0"), Start: start}
	if _, err := Open(context.Background(), o, Prompt{Title: "t #S", Dir: "/r/#(x)/#S", Argv: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	args := (*got)[0]
	if args[5] != "t ##S" || args[7] != "/r/##(x)/##S" {
		t.Fatalf("-T %q -d %q", args[5], args[7])
	}
}

// hold runs the popup's hold script under plain sh with stdin as given.
func hold(t *testing.T, stdin string, argv ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", holdScript, "sh"}, argv...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	return string(out), err
}

func TestHoldScriptRunsAfterEnter(t *testing.T) {
	out, err := hold(t, "\n\n", "printf", "ran")
	if err != nil {
		t.Fatalf("err = %v, out %q", err, out)
	}
	if want := "press Enter to start ran\n[press Enter to close] "; out != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
}

func TestHoldScriptStrayLineDoesNotStart(t *testing.T) {
	out, err := hold(t, "r\n", "printf", "ran")
	if err == nil || strings.Contains(out, "ran") {
		t.Fatalf("err = %v, out %q", err, out)
	}
}

func TestOpenNoClient(t *testing.T) {
	noServer := &tmuxtest.Fake{}
	cases := map[string]tmux.Client{
		"empty":        clients(""),
		"only control": clients("c\t5\t1"),
		"list fails":   noServer,
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, start := recorder(nil)
			_, err := Open(context.Background(), Options{Tmux: c, Start: start}, Prompt{Argv: []string{"x"}})
			if !errors.Is(err, ErrNoClient) {
				t.Fatalf("err = %v, want ErrNoClient", err)
			}
			if len(*got) != 0 {
				t.Fatalf("Start called: %q", *got)
			}
		})
	}
}

func TestOpenNoServerSaysSo(t *testing.T) {
	f := &tmuxtest.Fake{Func: func([]string) (string, error) {
		return "", &exec.ExitError{Stderr: []byte("no server running on /tmp/tmux-1000/default")}
	}}
	_, err := Open(context.Background(), Options{Tmux: f, Start: func(context.Context, ...string) error { return nil }}, Prompt{})
	if !errors.Is(err, ErrNoClient) {
		t.Fatalf("err = %v", err)
	}
	if want := "no attached tmux client (no tmux server)"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err, want)
	}
}

func TestOpenStartFailureIsNotNoClient(t *testing.T) {
	boom := errors.New("popup refused")
	_, start := recorder(boom)
	_, err := Open(context.Background(), Options{Tmux: clients("c\t1\t0"), Start: start}, Prompt{Argv: []string{"x"}})
	if !errors.Is(err, boom) || errors.Is(err, ErrNoClient) {
		t.Fatalf("err = %v", err)
	}
}

func TestStartCmdFailureWithinWindow(t *testing.T) {
	if _, err := startCmd("false"); err == nil {
		t.Fatal("startCmd(false) = nil, want exit error")
	}
}

func TestStartCmdQuickSuccessIsNotShown(t *testing.T) {
	if _, err := startCmd("true"); err == nil {
		t.Fatal("startCmd(true) = nil, want not-shown error")
	}
}

func TestStartCmdSurvivingChildReturnsNil(t *testing.T) {
	began := time.Now()
	p, err := startCmd("sleep", "5")
	if p != nil {
		t.Cleanup(func() { _ = p.Kill() })
	}
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 2*time.Second {
		t.Fatalf("startCmd took %v", d)
	}
}

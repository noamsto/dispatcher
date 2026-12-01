package sup

import (
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"
)

// rawCall writes line to the supervisor's socket as is, so a request can
// carry fields the Request type no longer has.
func rawCall(t *testing.T, sock, line string) Reply {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
	var rep Reply
	if err := json.NewDecoder(c).Decode(&rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

// TestRespondAllowRefusedForTTYPeerWithoutApproval: a same-uid process
// outside the child's tree that has a terminal and claims confirmation, as a
// worker-started pty or keys typed into a human's shell can, does not get an
// allow applied.
func TestRespondAllowRefusedForTTYPeerWithoutApproval(t *testing.T) {
	h := startEscalating(t, nil)
	id := h.ask(t, "r1")
	line := fmt.Sprintf(`{"v":1,"verb":"respond","req":%q,"verdict":"allow_once","digest":%q,"confirmed":true}`,
		id, h.digestOf(t, id))
	rep := rawCall(t, h.sock, line)
	if rep.OK || rep.Error != "no human confirmation" {
		t.Fatalf("allow from a tty peer without approval = %+v, want no human confirmation", rep)
	}
	if rows := h.rows(t, "refused"); len(rows) != 1 || rows[0]["error"] != "no human confirmation" {
		t.Fatalf("refused rows = %v", rows)
	}
	if d := h.fake(0).decisions(); len(d) != 0 {
		t.Fatalf("engine got %v from a refused allow", d)
	}
}

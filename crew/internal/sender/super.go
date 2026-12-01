package sender

import "context"

const superRule = "only the super agent session (CREW_SUPER set to this host's name) reads the federated fleet view"

// Super returns "" when the caller is the super agent session, else the
// refusal reason. It gates the federated fleet read and knobs only: Check never
// consults it, so it grants no bus write.
//
// The pane half fails closed like the overseer's, since a failed tmux read or
// ancestry walk would hide the stamped pane the caller sits in. A walk that
// ends at pid 1 with no pane passes: the detached fleet daemon, reparented away
// from the super agent's pane, reads the federated view too.
func Super(ctx context.Context, p Probes) string {
	if reason := p.superEnv(); reason != "" {
		return reason
	}
	rows, read := p.rows(ctx)
	s, ok, walked := p.anchor(rows)
	if !read || !walked {
		return "the pane stamps cannot be read (tmux list-panes or the process ancestry failed), and only a session outside every crew pane or in the super agent's pane passes"
	}
	if !ok || s.super() {
		return ""
	}
	if subject := s.describe(); subject != "" {
		return subject + ", not the super agent's (@crew_role super)"
	}
	return ""
}

func (p Probes) superEnv() string {
	if p.Getenv == nil {
		return "the session env cannot be read, and " + superRule
	}
	marked := p.Getenv("CREW_SUPER")
	if marked == "" {
		return superRule
	}
	if p.Getenv("CREW_WORKER_ID") != "" || p.Getenv("CREW_ROLE_ID") != "" {
		return "this is a worker or role session (CREW_WORKER_ID or CREW_ROLE_ID is set) and " + superRule
	}
	if p.Getenv("CREW_OVERSEER") != "" {
		return "CREW_SUPER and CREW_OVERSEER are both set; a session is the super agent or the overseer, never both"
	}
	self, err := p.self()
	if err != nil {
		return "this host's name cannot be read (" + err.Error() + "), so no session passes as the super agent"
	}
	if marked != self {
		return "CREW_SUPER is " + marked + ", not this host's name " + self + "; " + superRule
	}
	return ""
}

// super: the stamp the super agent's launch puts on its pane, which carries no
// branch, so @crew_id is not consulted for it.
func (s stamp) super() bool {
	return s.branch == "" && s.role == "super"
}

// describe names the stamps on a pane that is not the super agent's, or ""
// when it carries none.
func (s stamp) describe() string {
	switch {
	case s.branch != "" && (s.role == "" || s.role == "lead"):
		return "this pane is stamped as the lead of " + s.branch
	case s.branch != "":
		return "this pane is stamped as role:" + s.branch + ":" + s.role
	case s.overseer():
		return "this pane is stamped as the overseer's (@crew_role overseer)"
	case s.role != "":
		return "this pane is stamped @crew_role " + s.role
	case s.crew != "":
		return "this pane's window is stamped for crew " + s.crew
	}
	return ""
}

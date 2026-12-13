package status

import "testing"

func TestProtocol(t *testing.T) {
	const (
		crew   = "c1"
		worker = "worker:feat/x#s1-1"
	)
	disp := func(c, branch, proto string) string {
		if proto == "" {
			return `{"ts":1,"crew_id":"` + c + `","kind":"dispatch","branch":"` + branch + `"}`
		}
		return `{"ts":1,"crew_id":"` + c + `","kind":"dispatch","branch":"` + branch + `","protocol":"` + proto + `"}`
	}
	res := func(c, branch, proto string) string {
		if proto == "" {
			return `{"ts":2,"crew_id":"` + c + `","kind":"resume","branch":"` + branch + `"}`
		}
		return `{"ts":2,"crew_id":"` + c + `","kind":"resume","branch":"` + branch + `","protocol":"` + proto + `"}`
	}

	cases := []struct {
		name    string
		lines   []string
		crew    string
		from    string
		trusted string
		want    string
	}{
		{
			name:  "dispatch light returns light",
			lines: []string{disp(crew, "feat/x", "light")},
			crew:  crew, from: worker,
			want: "light",
		},
		{
			name:  "dispatch full returns full",
			lines: []string{disp(crew, "feat/x", "full")},
			crew:  crew, from: worker,
			want: "full",
		},
		{
			name:  "newest dispatch wins",
			lines: []string{disp(crew, "feat/x", "light"), disp(crew, "feat/x", "full")},
			crew:  crew, from: worker,
			want: "full",
		},
		{
			name:  "later resume overrides dispatch and stale trusted doc full to light",
			lines: []string{disp(crew, "feat/x", "full"), res(crew, "feat/x", "light")},
			crew:  crew, from: worker,
			trusted: "tier: standard\nprotocol: full\n",
			want:    "light",
		},
		{
			name:  "later resume overrides dispatch and stale trusted doc light to full",
			lines: []string{disp(crew, "feat/x", "light"), res(crew, "feat/x", "full")},
			crew:  crew, from: worker,
			trusted: "tier: standard\nprotocol: light\n",
			want:    "full",
		},
		{
			name:  "later dispatch overrides earlier resume",
			lines: []string{disp(crew, "feat/x", "full"), res(crew, "feat/x", "light"), disp(crew, "feat/x", "full")},
			crew:  crew, from: worker,
			trusted: "protocol: light\n",
			want:    "full",
		},
		{
			name:  "migrated run with empty trusted doc uses bus dispatch",
			lines: []string{disp(crew, "feat/x", "light")},
			crew:  crew, from: worker,
			trusted: "",
			want:    "light",
		},
		{
			name:  "pre-change run falls back to trusted doc header light",
			lines: []string{disp(crew, "feat/x", "")},
			crew:  crew, from: worker,
			trusted: "tier: standard\nprotocol: light\n\n## Task\nhello\n",
			want:    "light",
		},
		{
			name:  "pre-change run falls back to trusted doc header full",
			lines: []string{disp(crew, "feat/x", "")},
			crew:  crew, from: worker,
			trusted: "tier: standard\nprotocol: full\n\n## Task\nprotocol: light\n",
			want:    "full",
		},
		{
			name:  "protocol light inside Task body after blank line is ignored",
			lines: []string{disp(crew, "feat/x", "")},
			crew:  crew, from: worker,
			trusted: "tier: standard\n\n## Task\nprotocol: light\n",
			want:    "full",
		},
		{
			name:  "CRLF blank line stops header scan",
			lines: nil,
			crew:  crew, from: worker,
			trusted: "tier: standard\r\n\r\n## Task\r\nprotocol: light\r\n",
			want:    "full",
		},
		{
			name:  "CRLF header before blank line is read",
			lines: nil,
			crew:  crew, from: worker,
			trusted: "tier: standard\r\nprotocol: light\r\n\r\n## Task\r\n",
			want:    "light",
		},
		{
			name:  "neither bus nor trusted doc has protocol defaults to full",
			lines: []string{disp(crew, "feat/x", "")},
			crew:  crew, from: worker,
			trusted: "tier: standard\nkind: implement\n",
			want:    "full",
		},
		{
			name:  "nil log and empty trusted doc defaults to full",
			lines: nil, crew: crew, from: worker, trusted: "",
			want: "full",
		},
		{
			name: "wrong crew and wrong branch rows ignored",
			lines: []string{
				disp("c2", "feat/x", "light"),
				disp(crew, "feat/y", "light"),
				res("c2", "feat/x", "light"),
				res(crew, "feat/y", "light"),
				disp(crew, "feat/x", "full"),
			},
			crew: crew, from: worker,
			want: "full",
		},
		{
			name: "invalid non-light/full protocol values ignored",
			lines: []string{
				disp(crew, "feat/x", "light"),
				res(crew, "feat/x", "turbo"),
				`{"ts":3,"crew_id":"c1","kind":"dispatch","branch":"feat/x","protocol":123}`,
				`{"ts":4,"crew_id":"c1","kind":"resume","branch":"feat/x","protocol":null}`,
				`torn{`,
			},
			crew: crew, from: worker,
			want: "light",
		},
		{
			name:  "invalid protocol in trusted doc ignored and defaults to full",
			lines: nil,
			crew:  crew, from: worker,
			trusted: "protocol: fast\n",
			want:    "full",
		},
		{
			name: "non-dispatch non-resume row with protocol ignored",
			lines: []string{
				`{"ts":1,"crew_id":"c1","kind":"status","branch":"feat/x","protocol":"light"}`,
			},
			crew: crew, from: worker,
			want: "full",
		},
		{
			name:  "non-worker sender skips bus match and uses trusted doc",
			lines: []string{disp(crew, "feat/x", "light")},
			crew:  crew, from: "role:feat/x:reviewer",
			trusted: "protocol: full\n",
			want:    "full",
		},
		{
			name:  "worker without session suffix matches branch",
			lines: []string{disp(crew, "feat/x", "light")},
			crew:  crew, from: "worker:feat/x",
			want: "light",
		},
		{
			name:  "empty crew skips bus match",
			lines: []string{`{"ts":1,"crew_id":"","kind":"dispatch","branch":"feat/x","protocol":"light"}`},
			crew:  "", from: worker,
			trusted: "",
			want:    "full",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Protocol(tc.lines, tc.crew, tc.from, tc.trusted); got != tc.want {
				t.Errorf("Protocol(...) = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHeaderOnlyField(t *testing.T) {
	cases := []struct {
		name, doc, field, want string
	}{
		{"present in header", "tier: standard\nprotocol: light\n\n## Task\n", "protocol", "light"},
		{"body after blank line ignored", "tier: standard\n\n## Task\nprotocol: light\n", "protocol", ""},
		{"empty first match wins over later header line", "protocol:\nprotocol: light\n\n", "protocol", ""},
		{"protocol_dir does not match protocol", "protocol_dir: /tmp/p\n\n", "protocol", ""},
		{"leading blank line stops scan", "\nprotocol: light\n", "protocol", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := headerOnlyField(tc.doc, tc.field); got != tc.want {
				t.Errorf("headerOnlyField(%q, %q) = %q, want %q", tc.doc, tc.field, got, tc.want)
			}
		})
	}
}

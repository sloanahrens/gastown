package tmux

import (
	"strings"
	"testing"
)

const missingSandboxStderr = "Error:   × code: 'Some requested entity was not found', message: \"sandbox not found\""

//testpolicy:allow parallel — installs the process-wide session router, which another test must not see mid-run
func TestAbsenceReason(t *testing.T) {
	long := strings.Repeat("x", 200)
	goneLong := "no server running on " + long
	cases := []struct {
		name string
		has  reply
		list reply
		want string
	}{
		{"present", ok(""), ok(""), "session present on re-ask: the earlier read was wrong"},
		{"server gone", fail("no server running on /tmp/tmux-501/gt"), ok(""), "tmux server not running: no server running on /tmp/tmux-501/gt"},
		{"server gone long", fail(goneLong), ok(""), "tmux server not running: " + goneLong[:absenceTextLimit]},
		{"sandbox gone", fail(missingSandboxStderr), ok(""), "tmux server not running: " + missingSandboxStderr},
		{"session gone", fail("can't find session: gt-gone"), ok("gt-a\nhq-b\n\ngt-c"), "tmux server up, session absent; 3 other session(s): gt-a,hq-b,gt-c"},
		{"session gone alone", fail("can't find session: gt-gone"), ok(""), "tmux server up, session absent; 0 other session(s)"},
		{"session gone, six others", fail("can't find session: gt-gone"), ok("a\nb\nc\nd\ne\nf"), "tmux server up, session absent; 6 other session(s): a,b,c,d,e,..."},
		{"list fails", fail("can't find session: gt-gone"), fail("permission denied\nsecond line"), "tmux server up, session absent; list-sessions failed: permission denied"},
		{"probe fails", fail("permission denied\nsecond line"), ok(""), "probe failed: permission denied"},
		{"probe fails, no stderr", fail(""), ok(""), "probe failed: tmux has-session: exit status 1"},
		{"probe fails long", fail(long), ok(""), "probe failed: " + long[:absenceTextLimit]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScripted(bySub(map[string]reply{"has-session": tc.has, "list-sessions": tc.list}))
			if got := unitTmux(s, nil).AbsenceReason("gt-gone"); got != tc.want {
				t.Fatalf("AbsenceReason = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("routed session asks its own server", func(t *testing.T) {
		s := newScripted(answering(func(program string, args []string) reply {
			if program != "tmux" {
				return ok("")
			}
			if tmuxSub(args)[0] == "has-session" {
				return fail("can't find session: gt-r-n")
			}
			return ok("gt-r-other")
		}))
		host := unitTmux(s, nil)
		routed := newPrefixedForTest("gt", s, nil)
		SetSessionRouter(func(name string) *Tmux {
			if name == "gt-r-n" {
				return routed
			}
			return nil
		})
		t.Cleanup(func() { SetSessionRouter(nil) })

		want := "tmux server up, session absent; 1 other session(s): gt-r-other"
		if got := host.AbsenceReason("gt-r-n"); got != want {
			t.Fatalf("AbsenceReason = %q, want %q", got, want)
		}
		var subs []string
		for _, c := range s.all() {
			if c.name == "tmux" {
				t.Fatalf("the host's server was asked: %s", c)
			}
			if program, args := wrapped(c); program == "tmux" {
				subs = append(subs, tmuxSub(args)[0])
			}
		}
		if len(subs) != 2 || subs[0] != "has-session" || subs[1] != "list-sessions" {
			t.Fatalf("routed subcommands = %v, want has-session then list-sessions", subs)
		}
	})
}

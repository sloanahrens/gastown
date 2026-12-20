package deployerreissue

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestFreshPassword(t *testing.T) {
	t.Parallel()
	k, v := []string{"/usr/bin/sudo", "-k"}, []string{"/usr/bin/sudo", "-v"}
	tests := []struct {
		name        string
		fail        []string
		want, after [][]string
		ok          func(error) bool
	}{
		{"success", nil, [][]string{k, v}, [][]string{k, v, k}, func(err error) bool { return err == nil }},
		{"clear fails", k, [][]string{k}, [][]string{k}, func(err error) bool {
			return err != nil && strings.Contains(err.Error(), "clear sudo's cached password")
		}},
		{"prompt fails", v, [][]string{k, v}, [][]string{k, v}, func(err error) bool {
			return errors.Is(err, ErrPasswordNotEntered) && !strings.Contains(err.Error(), "sudo exited 1")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			release, err := FreshPassword(func(argv []string) error {
				calls = append(calls, argv)
				if slices.Equal(argv, tc.fail) {
					return errors.New("sudo exited 1")
				}
				return nil
			})
			if !tc.ok(err) || release == nil {
				t.Fatalf("err = %v, release nil = %v; want the %s row's result", err, release == nil, tc.name)
			}
			if !slices.EqualFunc(calls, tc.want, slices.Equal) {
				t.Errorf("calls = %v, want %v", calls, tc.want)
			}
			release()
			release()
			if !slices.EqualFunc(calls, tc.after, slices.Equal) {
				t.Errorf("calls after two releases = %v, want %v", calls, tc.after)
			}
		})
	}
}

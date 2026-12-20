package deployerreissue

import (
	"errors"
	"fmt"
	"sync"
)

// ErrPasswordNotEntered reports that sudo did not accept a password, so nothing was changed.
var ErrPasswordNotEntered = errors.New("sudo did not accept a password: nothing was changed")

// FreshPassword clears sudo's cached credential, prompts with sudo -v, and returns a release that clears it once more.
func FreshPassword(run func(argv []string) error) (release func(), err error) {
	if err := run([]string{"/usr/bin/sudo", "-k"}); err != nil {
		return func() {}, fmt.Errorf("clear sudo's cached password: %w", err)
	}
	if err := run([]string{"/usr/bin/sudo", "-v"}); err != nil {
		return func() {}, ErrPasswordNotEntered
	}
	var once sync.Once
	// Release ignores sudo -k's error: the run is ending either way.
	return func() { once.Do(func() { _ = run([]string{"/usr/bin/sudo", "-k"}) }) }, nil
}

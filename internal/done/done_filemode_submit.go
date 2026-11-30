package done

// SubmitAfterPush runs push once and, only when it succeeds, runs write once.
// A failed push returns its error and write never runs, so no submission is
// written for a branch that did not reach origin; otherwise write's error is
// returned.
func SubmitAfterPush(push, write func() error) error {
	if err := push(); err != nil {
		return err
	}
	return write()
}

package cmd

import "io"

// printSweepTimings writes one sweep run's timing lines to out unchanged and
// names the run on errOut. A failed write to either writer is returned.
func printSweepTimings(out, errOut io.Writer, run string, data []byte) error {
	if _, err := out.Write(data); err != nil {
		return err
	}
	_, err := io.WriteString(errOut, "sweep timings: run "+run+"\n")
	return err
}

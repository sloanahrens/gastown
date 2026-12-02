package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/spf13/cobra"
)

// nomatchBadWriter fails every Write, standing in for a closed output pipe.
type nomatchBadWriter struct{ err error }

func (w nomatchBadWriter) Write([]byte) (int, error) { return 0, w.err }

func TestNoAgentMatchJSON(t *testing.T) {
	t.Parallel()
	const message = "no agent bead found"
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	err := noAgentMatch(cmd, message, true, false)
	if code, ok := IsSilentExit(err); !ok || code != 1 || err.Error() == message {
		t.Fatalf("error = %v, want a silent exit 1", err)
	}
	var got struct {
		Error string `json:"error"`
	}
	if decodeErr := json.NewDecoder(&out).Decode(&got); decodeErr != nil {
		t.Fatalf("decoding the error object: %v", decodeErr)
	}
	if got.Error != message {
		t.Fatalf("error object = %q, want %q", got.Error, message)
	}
}

func TestNoAgentMatchQuietAndPlain(t *testing.T) {
	t.Parallel()
	const message = "no agent bead found"
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if code, ok := IsSilentExit(noAgentMatch(cmd, message, false, true)); !ok || code != 1 || out.Len() != 0 {
		t.Fatalf("quiet want a silent exit 1 and no output, wrote %q", out.String())
	}
	if err := noAgentMatch(cmd, message, false, false); err == nil || err.Error() != message {
		t.Fatalf("plain error = %v, want %q", err, message)
	}
}

func TestNoAgentMatchEncodeError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("output is closed")
	cmd := &cobra.Command{}
	cmd.SetOut(nomatchBadWriter{err: sentinel})
	if err := noAgentMatch(cmd, "no agent bead found", true, false); !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want the writer's error", err)
	}
}

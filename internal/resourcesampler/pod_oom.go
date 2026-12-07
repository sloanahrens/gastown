package resourcesampler

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/session"
)

type podOOMView struct {
	Spec struct {
		Containers []struct {
			Name      string `json:"name"`
			Resources struct {
				Limits map[string]string `json:"limits"`
			} `json:"resources"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		ContainerStatuses []struct {
			Name      string            `json:"name"`
			State     podContainerState `json:"state"`
			LastState podContainerState `json:"lastState"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

type podContainerState struct {
	Terminated *podTermination `json:"terminated"`
}
type podTermination struct {
	Reason     string `json:"reason"`
	FinishedAt string `json:"finishedAt"`
}

// podAgentOOM reports whether `kubectl get pod -o json` describes a pod whose
// agent container was OOM-killed, when it finished, and the memory limit its
// spec sets. Other pods are not killed and are no error; a limit that is not
// bytes or a Ki, Mi or Gi suffix is no limit. Bad JSON, and a bad finishedAt, are errors.
func podAgentOOM(podJSON []byte) (killed bool, finishedAt time.Time, memLimit *int64, err error) {
	var pod podOOMView
	if err := json.Unmarshal(podJSON, &pod); err != nil {
		return false, time.Time{}, nil, fmt.Errorf("pod oom: decode pod: %w", err)
	}
	var end *podTermination
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != "agent" {
			continue
		}
		if t := status.State.Terminated; t != nil && t.Reason == "OOMKilled" {
			end = t
		} else if t := status.LastState.Terminated; t != nil && t.Reason == "OOMKilled" {
			end = t
		}
		break
	}
	if end == nil {
		return false, time.Time{}, nil, nil
	}
	if end.FinishedAt == "" {
		return false, time.Time{}, nil, errors.New("pod oom: the agent's OOMKilled status has no finishedAt")
	}
	finished, err := time.Parse(time.RFC3339, end.FinishedAt)
	if err != nil {
		return false, time.Time{}, nil, fmt.Errorf("pod oom: the agent's OOMKilled status finished at %q: %w", end.FinishedAt, err)
	}
	for _, container := range pod.Spec.Containers {
		if container.Name != "agent" {
			continue
		}
		limit := container.Resources.Limits["memory"]
		mult := int64(1)
		if v, ok := strings.CutSuffix(limit, "Gi"); ok {
			limit, mult = v, 1<<30
		} else if v, ok := strings.CutSuffix(limit, "Mi"); ok {
			limit, mult = v, 1<<20
		} else if v, ok := strings.CutSuffix(limit, "Ki"); ok {
			limit, mult = v, 1<<10
		}
		n, perr := strconv.ParseInt(limit, 10, 64)
		if perr == nil && n >= 0 && n <= math.MaxInt64/mult {
			value := n * mult
			memLimit = &value
		}
		break
	}
	return true, finished, memLimit, nil
}

// podOOMSource is the row's source: a dead pod's OOMKilled status, not a
// seat's end read.
const podOOMSource = "pod-oom"

// RecordPodOOM writes the seat's end row for a dead sandbox pod whose agent was
// OOM-killed, appends it to the town's bead-peaks.jsonl, and reports whether it
// wrote one. podJSON is `kubectl get pod -o json` output, read by podAgentOOM.
// A pod that was not killed writes nothing and returns no error; a parser
// refusal, a record seatFromRecord refuses, an empty town root, and a failed
// append each return their error and write no row.
func RecordPodOOM(townRoot string, rec session.SandboxRecord, podJSON []byte) (bool, error) {
	seat, err := seatFromRecord(rec)
	if err != nil {
		return false, fmt.Errorf("pod oom: %w", err)
	}
	killed, endedAt, limit, err := podAgentOOM(podJSON)
	if err != nil || !killed {
		return false, err
	}
	if townRoot == "" {
		return false, errors.New("pod oom: the town root is empty, so the row has no file to go to")
	}
	// The kernel killed the agent at its limit, so the peak is the limit; a pod
	// whose limit does not read has no peak to state and writes 0.
	var peak int64
	if limit != nil {
		peak = *limit
	}
	var started *string
	if !rec.CreatedAt.IsZero() {
		started = optionalString(rec.CreatedAt.UTC().Format(tsLayout))
	}
	kills := int64(1)
	row := PeakRow{V: SchemaVersion, Bead: optionalString(seat.Bead), Rig: optionalString(seat.Rig),
		Polecat: optionalString(seat.Polecat), Sandbox: seat.Name, StartedAt: started,
		EndedAt: endedAt.UTC().Format(tsLayout), PeakMemBytes: peak, MemLimitBytes: limit,
		OOMKills: &kills, Source: podOOMSource}
	if err := appendSeatPeak(seatPeakMetricsDir(townRoot), row); err != nil {
		return false, err
	}
	return true, nil
}

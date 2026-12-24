package resourcesampler

import (
	"encoding/json"
	"fmt"
	"time"
)

// ContainerReading is one container's CPU and memory in a kubelet stats summary;
// a nil pointer marks a value the summary left out.
type ContainerReading struct {
	Pod                     string
	Namespace               string
	Container               string
	CPUUsageCoreNanoSeconds *int64
	CPUTime                 *time.Time
	MemoryWorkingSetBytes   *int64
}

type statsSummary struct {
	Pods []struct {
		PodRef struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"podRef"`
		Containers []struct {
			Name string `json:"name"`
			CPU  struct {
				Time                 string `json:"time"`
				UsageCoreNanoSeconds *int64 `json:"usageCoreNanoSeconds"`
			} `json:"cpu"`
			Memory struct {
				WorkingSetBytes *int64 `json:"workingSetBytes"`
			} `json:"memory"`
		} `json:"containers"`
	} `json:"pods"`
}

// ParseStatsSummary parses a kubelet stats summary into one reading per pod container, in summary order.
// A missing cpu or memory block leaves its values nil. Unparsable JSON, a negative count or a
// cpu.time that is not RFC3339 is an error and no readings.
func ParseStatsSummary(text string) ([]ContainerReading, error) {
	var summary statsSummary
	if err := json.Unmarshal([]byte(text), &summary); err != nil {
		return nil, fmt.Errorf("kubelet stats summary: %w", err)
	}
	var readings []ContainerReading
	for _, pod := range summary.Pods {
		for _, c := range pod.Containers {
			if c.CPU.UsageCoreNanoSeconds != nil && *c.CPU.UsageCoreNanoSeconds < 0 {
				return nil, fmt.Errorf("kubelet stats summary: cpu.usageCoreNanoSeconds = %d, want a non-negative count", *c.CPU.UsageCoreNanoSeconds)
			}
			if c.Memory.WorkingSetBytes != nil && *c.Memory.WorkingSetBytes < 0 {
				return nil, fmt.Errorf("kubelet stats summary: memory.workingSetBytes = %d, want a non-negative count", *c.Memory.WorkingSetBytes)
			}
			r := ContainerReading{Pod: pod.PodRef.Name, Namespace: pod.PodRef.Namespace, Container: c.Name,
				CPUUsageCoreNanoSeconds: c.CPU.UsageCoreNanoSeconds, MemoryWorkingSetBytes: c.Memory.WorkingSetBytes}
			if c.CPU.Time != "" {
				at, err := time.Parse(time.RFC3339, c.CPU.Time)
				if err != nil {
					return nil, fmt.Errorf("kubelet stats summary: container %s cpu.time %q: %w", c.Name, c.CPU.Time, err)
				}
				r.CPUTime = &at
			}
			readings = append(readings, r)
		}
	}
	return readings, nil
}

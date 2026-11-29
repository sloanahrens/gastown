package imagelog_test

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
)

// TestStepsReadsTheLayers drives one block through Steps: a cached step and a
// rebuilt one come back with their stage and seconds, while the [internal] and
// FROM steps, which build no layer, do not. Keeping a skipped step as a layer,
// or dropping a verdict, turns a row red.
func TestStepsReadsTheLayers(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.000000001Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00.100000001Z #1 [internal] load build definition from Dockerfile
2026-11-27T18:00:00.300000001Z #2 [build 1/2] FROM docker.io/library/golang:1.27-bookworm
2026-11-27T18:00:00.400000001Z #2 DONE 0.6s
2026-11-27T18:00:00.500000001Z #3 [build 2/2] RUN CGO_ENABLED=1 go build -o /out/mango ./cmd/mango
2026-11-27T18:00:00.600000001Z #3 CACHED
2026-11-27T18:00:00.900000001Z #4 [2/2] COPY --from=build /out/mango /mango
2026-11-27T18:00:01.000000001Z #4 DONE 0.1s
2026-11-27T18:00:01.100000001Z #5 naming to forgejo:3000/bot-registry/mango:green-abc 0.0s done`
	blocks, err := imagelog.Blocks(log)
	if err != nil {
		t.Fatalf("Blocks: %v", err)
	}
	steps, err := blocks[0].Steps()
	if err != nil {
		t.Fatalf("Steps: %v", err)
	}
	want := []imagelog.Step{
		{Stage: "build", Key: "#3", Instruction: "RUN CGO_ENABLED=1 go build -o /out/mango ./cmd/mango", Cached: true},
		{Key: "#4", Instruction: "COPY --from=build /out/mango /mango", Seconds: 0.1},
	}
	if len(steps) != len(want) {
		t.Fatalf("Steps returned %d steps, want %d: %+v", len(steps), len(want), steps)
	}
	for i, w := range want {
		if g := steps[i]; g != w {
			t.Errorf("step %d = %+v, want %+v", i, g, w)
		}
	}
}

// TestStepsRefusesALineItCannotRead holds each refusal: a layer step with no
// verdict after it, and a DONE line whose value is not a duration, are errors
// naming the line, never a shorter list.
func TestStepsRefusesALineItCannotRead(t *testing.T) {
	t.Parallel()
	const block = `2026-11-27T18:00:00Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00Z #1 [1/2] FROM ubuntu:24.04
2026-11-27T18:00:00Z #1 DONE 0.0s
`
	const named = "2026-11-27T18:00:00Z #9 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done\n"
	cases := []struct {
		name string
		log  string
		want string
	}{
		{
			name: "step with no verdict",
			log:  block + "2026-11-27T18:00:00Z #2 [2/2] RUN true\n" + named,
			want: `line 4 (2026-11-27T18:00:00Z): the step "RUN true" has no CACHED or DONE line after it`,
		},
		{
			name: "DONE with no duration",
			log:  block + "2026-11-27T18:00:00Z #2 [2/2] RUN true\n2026-11-27T18:00:00Z #2 DONE soon\n" + named,
			want: `line 5 (2026-11-27T18:00:00Z): the DONE line gives "soon"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			blocks, err := imagelog.Blocks(tc.log)
			if err != nil {
				t.Fatalf("Blocks: %v", err)
			}
			steps, err := blocks[0].Steps()
			if err == nil || steps != nil {
				t.Fatalf("Steps returned %v with error %v, want no list and an error naming %q", steps, err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Steps error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

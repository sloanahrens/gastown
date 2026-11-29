package imagelog

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestLayersMarksTheFirstRebuiltStepOfEachStage drives steps through layersOf:
// the lowest rebuilt step of each stage is first, its later rebuilt steps are
// after, and a cached step has no mark. Marking a cached step, marking the last
// rebuilt step of a stage as first, or sharing one first slot across stages
// turns a row red.
func TestLayersMarksTheFirstRebuiltStepOfEachStage(t *testing.T) {
	t.Parallel()
	steps := []Step{
		{Stage: "build", Key: "#3", Instruction: "RUN go build ./cmd/mango", Cached: true},
		{Stage: "build", Key: "#4", Instruction: "RUN go mod download", Seconds: 1.5},
		{Key: "#5", Instruction: "COPY bin/gt /usr/local/bin/gt", Seconds: 0.1},
		{Stage: "build", Key: "#6", Instruction: "RUN go vet ./...", Seconds: 2},
		{Key: "#7", Instruction: "RUN ln -s /opt/gt/gt /usr/local/bin/gt", Cached: true},
		{Key: "#8", Instruction: "COPY --from=build /out/mango /mango", Seconds: 0.3},
	}
	want := []Layer{
		{Step: steps[0], Rebuilt: ""},
		{Step: steps[1], Rebuilt: RebuiltFirst},
		{Step: steps[2], Rebuilt: RebuiltFirst},
		{Step: steps[3], Rebuilt: RebuiltAfter},
		{Step: steps[4], Rebuilt: ""},
		{Step: steps[5], Rebuilt: RebuiltAfter},
	}
	got := layersOf(steps)
	if !slices.Equal(got, want) {
		t.Errorf("layersOf:\n got %+v\nwant %+v", got, want)
	}
}

// TestParseLayersAnswersEachBuildsLayers drives a two-build log; mixing the builds' steps turns it red.
func TestParseLayersAnswersEachBuildsLayers(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.1Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00.2Z #1 [build 1/2] RUN go build -o /out/mango ./cmd/mango
2026-11-27T18:00:00.3Z #1 DONE 12.5s
2026-11-27T18:00:00.4Z #2 [2/2] COPY --from=build /out/mango /mango
2026-11-27T18:00:00.5Z #2 CACHED
2026-11-27T18:00:00.6Z #3 naming to forgejo:3000/bot-registry/mango:green-abc 0.0s done
2026-11-27T18:00:01.1Z #0 building with "default" instance using docker driver
2026-11-27T18:00:01.2Z #1 [1/1] RUN apk add --no-cache ca-certificates
2026-11-27T18:00:01.3Z #1 DONE 1.2s
2026-11-27T18:00:01.4Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done`
	want := []Image{
		{Name: "mango", Layers: []Layer{
			{Step: Step{Stage: "build", Key: "#1", Instruction: "RUN go build -o /out/mango ./cmd/mango", Seconds: 12.5}, Rebuilt: RebuiltFirst},
			{Step: Step{Key: "#2", Instruction: "COPY --from=build /out/mango /mango", Cached: true}},
		}},
		{Name: "gastown-daemon", Layers: []Layer{
			{Step: Step{Key: "#1", Instruction: "RUN apk add --no-cache ca-certificates", Seconds: 1.2}, Rebuilt: RebuiltFirst},
		}},
	}
	got, err := ParseLayers(log)
	if err != nil {
		t.Fatalf("ParseLayers: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseLayers:\n got %+v\nwant %+v", got, want)
	}
}

// TestParseLayersRefusesALogItCannotRead takes each refusal; a partial list turns a row red.
func TestParseLayersRefusesALogItCannotRead(t *testing.T) {
	t.Parallel()
	const from = `2026-11-27T18:00:00Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00Z #1 [1/2] FROM ubuntu:24.04
2026-11-27T18:00:00Z #1 DONE 0.0s
`
	const named = "2026-11-27T18:00:00Z #9 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done\n"
	cases := []struct{ name, log, want string }{
		{"no build block", "2026-11-27T18:00:00Z nothing here builds an image\n", "holds no image build"},
		{"step with no verdict", from + "2026-11-27T18:00:00Z #2 [2/2] RUN true\n" + named, "has no CACHED or DONE line after it"},
		{"build with no layer", `2026-11-27T18:00:00Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00Z #1 [internal] load build definition from Dockerfile
2026-11-27T18:00:00Z #1 DONE 0.0s
2026-11-27T18:00:00Z #2 [1/1] FROM ubuntu:24.04
2026-11-27T18:00:00Z #2 DONE 0.0s
` + named, "has no layer step"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			images, err := ParseLayers(tc.log)
			if err == nil || images != nil {
				t.Fatalf("ParseLayers returned %v with error %v, want no images and an error naming %q", images, err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ParseLayers error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

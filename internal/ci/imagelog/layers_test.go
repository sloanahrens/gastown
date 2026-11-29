package imagelog

import (
	"slices"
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

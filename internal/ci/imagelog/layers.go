package imagelog

const (
	// RebuiltFirst and RebuiltAfter are why a layer was rebuilt: the
	// lowest-numbered rebuilt step of a stage started its chain, and every
	// other rebuilt step of that stage came after it. No cause beyond that
	// order is claimed.
	RebuiltFirst = "first"
	RebuiltAfter = "after"
)

// Image is one image build in the log and the layers it built, in step order.
type Image struct {
	Name   string
	Layers []Layer
}

// Layer is one layer step of a build: its Step fields, and its Rebuilt mark,
// RebuiltFirst or RebuiltAfter for a rebuilt step and "" for a cached one.
type Layer struct {
	Step
	Rebuilt string
}

// layersOf marks each step. Steps arrive in log order, which is the order of
// their numbers, so the first rebuilt step seen in a stage is its
// lowest-numbered one and starts the chain; the stage's later rebuilt steps
// are after it. A cached step has no mark.
func layersOf(steps []Step) []Layer {
	first := map[string]bool{}
	layers := make([]Layer, 0, len(steps))
	for _, s := range steps {
		l := Layer{Step: s}
		if !s.Cached {
			l.Rebuilt = RebuiltAfter
			if !first[s.Stage] {
				l.Rebuilt = RebuiltFirst
				first[s.Stage] = true
			}
		}
		layers = append(layers, l)
	}
	return layers
}

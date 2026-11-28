package taskmap

// The placement for `sweep`, the parent of the cluster sweep's readers.
func init() {
	Register(
		Entry{
			Path:  "sweep",
			Group: "review",
			Use:   "Use this to read the cluster sweep's own results, such as how long each run took.",
		},
	)
}

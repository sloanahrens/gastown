package taskmap

func init() {
	Register(
		Entry{Path: "bd route", Group: "dolt", Use: "Use this to manage one prefix's backend in the town's routes file."},
		Entry{Path: "bd route set-backend", Group: "dolt", Use: "Use this to flip a rig's route to the tracker or back to dolt with a labeled backup of routes.jsonl.", Check: "gt bd route set-backend prints a line starting route"},
	)
}

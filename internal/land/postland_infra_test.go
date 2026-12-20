package land

import "testing"

func TestPostLandInfraSignature(t *testing.T) {
	t.Parallel()
	const fetchLine = "2026-12-20T01:05:04.7947958Z unable to fetch container logs: Cannot connect to the Docker daemon at tcp://127.0.0.1:2376. Is the docker daemon running?"
	const finallyLine = "2026-12-20T01:05:15.5821917Z Error occurred running finally: Error occurred running finally: failed to create exec: Cannot connect to the Docker daemon at tcp://127.0.0.1:2376. Is the docker daemon running?"
	const wantReason = "the runner lost its docker daemon (the job log's runner lines say it cannot connect)"
	tests := []struct {
		name       string
		log        string
		wantReason string
	}{
		{"the runner could not fetch container logs", fetchLine, wantReason},
		{"the runner's finally step could not reach the daemon", finallyLine, wantReason},
		{"a log holding both runner lines", fetchLine + "\n" + finallyLine, wantReason},
		{"the phrase on an unprefixed test-output line", "unable to fetch container logs: Cannot connect to the Docker daemon", ""},
		{"a prefixed line without the phrase", "2026-12-20T01:05:04.7947958Z unable to fetch container logs: other error", ""},
		{"an empty log", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reason, ok := PostLandInfraSignature(tt.log)
			if ok != (tt.wantReason != "") || reason != tt.wantReason {
				t.Fatalf("PostLandInfraSignature = (%q, %v), want (%q, %v)", reason, ok, tt.wantReason, tt.wantReason != "")
			}
		})
	}
}

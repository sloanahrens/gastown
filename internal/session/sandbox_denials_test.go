package session

import "testing"

func TestSeatDenialsLines(t *testing.T) {
	t.Parallel()

	const (
		denied  = "[1775014132.690] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl(64) -> httpbin.org:443 [policy:- engine:opa]"
		blocked = "[1775014133.001] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] BLOCKED /usr/bin/wget(71) -> example.com:80 [policy:- engine:opa]"
		post    = "[1775014133.002] [sandbox] [OCSF ] [ocsf] HTTP:POST [MED] DENIED example.com/api [policy:- engine:opa]"
		allowed = "[1775014133.003] [sandbox] [OCSF ] [ocsf] NET:OPEN [LOW] ALLOWED /usr/bin/git(99) -> github.com:443 [policy:- engine:opa]"
		start   = "[1775014113.058] [sandbox] [INFO ] [openshell_sandbox] Starting sandbox"
		plain   = "[1775014133.900] [sandbox] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl"
	)

	tests := []struct {
		name string
		log  string
		want string
	}{
		{
			name: "denied and blocked in order among allowed and non-OCSF lines",
			log:  start + "\n" + denied + "\n" + allowed + "\n" + blocked + "\n",
			want: denied + "\n" + blocked + "\n",
		},
		{
			name: "empty log",
			log:  "",
			want: "",
		},
		{
			name: "no denial lines",
			log:  start + "\n" + allowed + "\n",
			want: "",
		},
		{
			name: "non-OCSF line holding DENIED is not a denial",
			log:  plain + "\n",
			want: "",
		},
		{
			name: "HTTP POST denied line",
			log:  post + "\n",
			want: post + "\n",
		},
		{
			name: "final matching line without newline gains one",
			log:  start + "\n" + denied,
			want: denied + "\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sandboxDenialLines(tt.log); got != tt.want {
				t.Errorf("sandboxDenialLines(%q) = %q, want %q", tt.log, got, tt.want)
			}
		})
	}
}

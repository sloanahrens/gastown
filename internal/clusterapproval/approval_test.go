package clusterapproval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) {
	os.Exit(unittier.Main(m))
}

var goodSHA = strings.Repeat("a1", 32)

const (
	approvedText = "2026-11-18T12:00:00Z"
	expiresText  = "2026-11-18T18:00:00Z"
	goodID       = "0123456789ab"
)

// recordText is a JSON object of the given keys. A string value is quoted and
// any other value is encoded as JSON, so a row can pass null; keys are sorted
// so the body does not depend on map iteration.
func recordText(fields map[string]any) string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var body strings.Builder
	body.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			body.WriteByte(',')
		}
		value, _ := json.Marshal(fields[key])
		fmt.Fprintf(&body, "%q:%s", key, value)
	}
	body.WriteByte('}')
	return body.String()
}

// duplicatedKey is the good record with key written twice, which a Go map
// cannot express.
func duplicatedKey(key string) string {
	fields := goodRecord()
	value, err := json.Marshal(fields[key])
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("{%q:%s,%s", key, value, recordText(fields)[1:])
}

// goodRecord is the fields of a record ParseRecord accepts; each refusal row
// changes or drops one.
func goodRecord() map[string]any {
	return map[string]any{
		"act":         ActApplyPlan,
		"cluster":     ClusterControl,
		"plan_sha256": goodSHA,
		"proposal_id": goodID,
		"approved_at": approvedText,
		"expires_at":  expiresText,
	}
}

func with(fields map[string]any, changes map[string]any) map[string]any {
	out := maps.Clone(fields)
	for key, value := range changes {
		out[key] = value
	}
	return out
}

func without(fields map[string]any, keys ...string) map[string]any {
	out := maps.Clone(fields)
	for _, key := range keys {
		delete(out, key)
	}
	return out
}

func TestClusterApprovalParse(t *testing.T) {
	t.Parallel()
	approved := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	accepted := Record{
		Act:        ActApplyPlan,
		Cluster:    ClusterControl,
		PlanSHA256: goodSHA,
		ProposalID: goodID,
		ApprovedAt: approved,
		ExpiresAt:  approved.Add(6 * time.Hour),
	}
	longest := accepted
	longest.ExpiresAt = approved.Add(MaxValidity)

	tests := []struct {
		name    string
		body    string
		want    *Record
		wantErr string
	}{
		{"good", recordText(goodRecord()), &accepted, ""},
		{"good at the longest window", recordText(with(goodRecord(), map[string]any{"expires_at": "2026-11-19T12:00:00Z"})), &longest, ""},
		{"unknown key", recordText(with(goodRecord(), map[string]any{"extra": "1"})), nil, "unknown key"},
		{"act key in the wrong case", recordText(with(goodRecord(), map[string]any{"Act": ActApplyPlan})), nil, "unknown key"},
		{"sha key in the wrong case", recordText(with(goodRecord(), map[string]any{"PLAN_SHA256": goodSHA})), nil, "unknown key"},
		{"duplicate act key", duplicatedKey("act"), nil, "twice"},
		{"missing act", recordText(without(goodRecord(), "act")), nil, "has no act"},
		{"empty act", recordText(with(goodRecord(), map[string]any{"act": ""})), nil, "has no act"},
		{"null act", recordText(with(goodRecord(), map[string]any{"act": nil})), nil, "has no act"},
		{"act is not a string", recordText(with(goodRecord(), map[string]any{"act": 5})), nil, "not a JSON string"},
		{"cluster is not a string", recordText(with(goodRecord(), map[string]any{"cluster": 5})), nil, "cluster is not a JSON string"},
		{"sha is not a string", recordText(with(goodRecord(), map[string]any{"plan_sha256": 5})), nil, "plan_sha256 is not a JSON string"},
		{"proposal_id is not a string", recordText(with(goodRecord(), map[string]any{"proposal_id": 5})), nil, "proposal_id is not a JSON string"},
		{"empty sha", recordText(with(goodRecord(), map[string]any{"plan_sha256": ""})), nil, "plan_sha256"},
		{"short sha", recordText(with(goodRecord(), map[string]any{"plan_sha256": goodSHA[:63]})), nil, "plan_sha256"},
		{"upper-case sha", recordText(with(goodRecord(), map[string]any{"plan_sha256": strings.ToUpper(goodSHA)})), nil, "plan_sha256"},
		{"missing cluster", recordText(without(goodRecord(), "cluster")), nil, "cluster"},
		{"null cluster", recordText(with(goodRecord(), map[string]any{"cluster": nil})), nil, "cluster"},
		{"unknown cluster", recordText(with(goodRecord(), map[string]any{"cluster": "production"})), nil, "cluster"},
		{"missing proposal_id", recordText(without(goodRecord(), "proposal_id")), nil, "has no proposal_id"},
		{"empty proposal_id", recordText(with(goodRecord(), map[string]any{"proposal_id": ""})), nil, "has no proposal_id"},
		{"null proposal_id", recordText(with(goodRecord(), map[string]any{"proposal_id": nil})), nil, "has no proposal_id"},
		{"missing approved_at", recordText(without(goodRecord(), "approved_at")), nil, "no approved_at"},
		{"null approved_at", recordText(with(goodRecord(), map[string]any{"approved_at": nil})), nil, "no approved_at"},
		{"approved_at is not a time", recordText(with(goodRecord(), map[string]any{"approved_at": "yesterday"})), nil, "not an RFC 3339 time"},
		{"expires_at is not a time", recordText(with(goodRecord(), map[string]any{"expires_at": "yesterday"})), nil, "not an RFC 3339 time"},
		{"missing expires_at", recordText(without(goodRecord(), "expires_at")), nil, "no expires_at"},
		{"non-UTC approved_at", recordText(with(goodRecord(), map[string]any{"approved_at": "2026-11-18T13:00:00+01:00"})), nil, "approved_at is not in UTC"},
		{"non-UTC expires_at", recordText(with(goodRecord(), map[string]any{"expires_at": "2026-11-18T11:00:00-07:00"})), nil, "expires_at is not in UTC"},
		{"zero window", recordText(with(goodRecord(), map[string]any{"expires_at": approvedText})), nil, "not after approved_at"},
		{"negative window", recordText(with(goodRecord(), map[string]any{"expires_at": "2026-11-18T11:00:00Z"})), nil, "not after approved_at"},
		{"window over the longest", recordText(with(goodRecord(), map[string]any{"expires_at": "2026-11-19T12:00:01Z"})), nil, "more than"},
		{"not an object", "[]", nil, "not one JSON object"},
		{"empty body", "", nil, "not one JSON object"},
		{"truncated key", `{"act`, nil, "read the approval record"},
		{"truncated value", `{"act":`, nil, "read the value"},
		{"no closing brace", `{"act":"apply-plan"`, nil, "read the approval record"},
		{"trailing data", recordText(goodRecord()) + "{}", nil, "trailing data"},
		{"trailing garbage", recordText(goodRecord()) + "xx", nil, "trailing data"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRecord([]byte(tt.body))
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("ParseRecord accepted a record it must refuse: %+v", got)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %q, want it to name %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRecord: %v", err)
			}
			if !sameRecord(got, *tt.want) {
				t.Errorf("record = %+v, want %+v", got, *tt.want)
			}
		})
	}
}

func TestParseRecordActMustBeKnown(t *testing.T) {
	t.Parallel()
	// The free-text act is built from parts so the token is not a literal in the
	// file; the refusal must name none of its parts.
	parts := []string{"sk", "live", "7f3a"}
	token := strings.Join(parts, "-")
	tests := []struct {
		name    string
		act     string
		noEcho  []string // parts the refusal must not echo; the row also runs Verify
		wantErr string
	}{
		{"known act parses", ActApplyPlan, nil, ""},
		{"another act is refused", "rollback", nil, "not a known act"},
		{"empty act keeps its refusal", "", nil, "has no act"},
		{"free text is refused without echoing it", token, parts, "not a known act"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRecord([]byte(recordText(with(goodRecord(), map[string]any{"act": tt.act}))))
			switch {
			case tt.wantErr == "":
				if err != nil {
					t.Fatalf("ParseRecord: %v", err)
				}
				if got.Act != ActApplyPlan {
					t.Errorf("act = %q, want %q", got.Act, ActApplyPlan)
				}
				return
			case err == nil:
				t.Fatalf("ParseRecord accepted a record with act %q", tt.act)
			case !strings.Contains(err.Error(), tt.wantErr):
				t.Errorf("error = %q, want it to name %q", err, tt.wantErr)
			}
			for _, part := range tt.noEcho {
				if strings.Contains(err.Error(), part) {
					t.Errorf("error %q echoes the act part %q", err, part)
				}
			}
			// Verify echoes the act of a Record built in code; ParseRecord is the
			// guard that keeps that free text out of a parsed record.
			if tt.noEcho != nil {
				if verr := Verify(Record{Act: tt.act}, Plan{}, nil, time.Time{}); verr == nil || !strings.Contains(verr.Error(), token) {
					t.Errorf("Verify error = %v, want it to echo the act %q", verr, token)
				}
			}
		})
	}
}

// sameRecord reports whether a and b name the same approval in the same UTC
// form.
func sameRecord(a, b Record) bool {
	return a.Act == b.Act && a.Cluster == b.Cluster && a.PlanSHA256 == b.PlanSHA256 &&
		a.ProposalID == b.ProposalID && a.ApprovedAt.Equal(b.ApprovedAt) &&
		a.ExpiresAt.Equal(b.ExpiresAt) &&
		a.ApprovedAt.Location() == time.UTC && a.ExpiresAt.Location() == time.UTC
}

func TestClusterApprovalProposal(t *testing.T) {
	t.Parallel()
	plan := func(versions map[string]string) Plan {
		return Plan{
			Cluster:  ClusterControl,
			SHA256:   goodSHA,
			Phases:   []string{"policy", "workloads"},
			Versions: versions,
		}
	}
	body, id, err := NewProposal(plan(map[string]string{
		"apps/gt/deployer": "100",
		"batch/gt/nightly": "200",
	}))
	if err != nil {
		t.Fatalf("NewProposal: %v", err)
	}

	wantBody := `{"act":"apply-plan","cluster":"control","plan_sha256":"` + goodSHA + `","phases":["policy","workloads"],"versions":{"apps/gt/deployer":"100","batch/gt/nightly":"200"}}`
	if string(body) != wantBody {
		t.Fatalf("proposal = %s, want %s", body, wantBody)
	}
	sum := sha256.Sum256(body)
	if wantID := hex.EncodeToString(sum[:])[:12]; id != wantID {
		t.Fatalf("id = %q, want %q", id, wantID)
	}

	// The same plan built by filling its Versions map in the other order has
	// the same bytes and id.
	reversed := map[string]string{}
	reversed["batch/gt/nightly"] = "200"
	reversed["apps/gt/deployer"] = "100"
	reversedBody, reversedID, err := NewProposal(plan(reversed))
	if err != nil {
		t.Fatalf("NewProposal: %v", err)
	}
	if !bytes.Equal(body, reversedBody) || id != reversedID {
		t.Errorf("the same plan in another map order gave %s id %q, want %s id %q", reversedBody, reversedID, body, id)
	}

	// Moving one live version changes both the bytes and the id.
	movedBody, movedID, err := NewProposal(plan(map[string]string{
		"apps/gt/deployer": "101",
		"batch/gt/nightly": "200",
	}))
	if err != nil {
		t.Fatalf("NewProposal: %v", err)
	}
	if bytes.Equal(body, movedBody) || id == movedID {
		t.Errorf("a moved version gave %s id %q, want bytes and id that differ from %s id %q", movedBody, movedID, body, id)
	}
}

func TestClusterApprovalProposalDaemonHold(t *testing.T) {
	t.Parallel()
	base := Plan{Cluster: ClusterControl, SHA256: goodSHA, Phases: []string{"policy", "workloads"}, Versions: map[string]string{"apps/gt/deployer": "100", "batch/gt/nightly": "200"}}
	head := `{"act":"apply-plan","cluster":"control","plan_sha256":"` + goodSHA + `","phases":["policy","workloads"],"versions":{"apps/gt/deployer":"100","batch/gt/nightly":"200"}`
	tests := []struct{ name, hold, want string }{
		{"no hold keeps the bytes and id", "", head + `}`},
		{"another hold gets another id", "hold the daemon longer", head + `,"daemon_hold":"hold the daemon longer"}`},
		{"hold is written after versions", "hold the daemon", head + `,"daemon_hold":"hold the daemon"}`},
	}
	ids := []string{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, id, err := NewProposal(withPlan(base, func(p *Plan) { p.DaemonHold = tt.hold }))
			if err != nil {
				t.Fatalf("NewProposal: %v", err)
			}
			if string(body) != tt.want {
				t.Errorf("proposal = %s, want %s", body, tt.want)
			}
			if sum := sha256.Sum256([]byte(tt.want)); id != hex.EncodeToString(sum[:])[:12] {
				t.Errorf("id = %q, want the id of %s", id, tt.want)
			}
			for _, prev := range ids {
				if prev == id {
					t.Errorf("id %q equals an earlier plan's id, want a different id", id)
				}
			}
			ids = append(ids, id)
		})
	}
}

func TestClusterApprovalProposalRefuses(t *testing.T) {
	t.Parallel()
	valid := Plan{
		Cluster: ClusterControl,
		SHA256:  goodSHA,
		Phases:  []string{"policy", "workloads"},
	}
	tests := []struct {
		name string
		plan Plan
	}{
		{"empty cluster", withPlan(valid, func(p *Plan) { p.Cluster = "" })},
		{"unknown cluster", withPlan(valid, func(p *Plan) { p.Cluster = "production" })},
		{"empty sha", withPlan(valid, func(p *Plan) { p.SHA256 = "" })},
		{"short sha", withPlan(valid, func(p *Plan) { p.SHA256 = goodSHA[:63] })},
		{"upper-case sha", withPlan(valid, func(p *Plan) { p.SHA256 = strings.ToUpper(goodSHA) })},
		{"nil phases", withPlan(valid, func(p *Plan) { p.Phases = nil })},
		{"empty phases", withPlan(valid, func(p *Plan) { p.Phases = []string{} })},
		{"unknown phase", withPlan(valid, func(p *Plan) { p.Phases = []string{"secrets"} })},
		{"phases out of order", withPlan(valid, func(p *Plan) { p.Phases = []string{"workloads", "policy"} })},
		{"duplicate phase", withPlan(valid, func(p *Plan) { p.Phases = []string{"policy", "policy"} })},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, id, err := NewProposal(tt.plan)
			if err == nil {
				t.Fatalf("NewProposal accepted an invalid plan and returned %s", body)
			}
			if body != nil || id != "" {
				t.Errorf("NewProposal returned bytes %s and id %q with its error, want neither", body, id)
			}
		})
	}
}

func TestClusterApprovalProposalRefusesDaemonHold(t *testing.T) {
	t.Parallel()
	valid := Plan{Cluster: ClusterControl, SHA256: goodSHA, Phases: []string{"policy", "workloads"}}
	for _, tt := range []struct{ name, hold, wantErr string }{
		{"over 200 bytes", strings.Repeat("a", 201), "daemon_hold is 201 bytes"},
		{"a newline", "hold\nline", "daemon_hold has a control character"},
	} {
		if _, _, err := NewProposal(withPlan(valid, func(p *Plan) { p.DaemonHold = tt.hold })); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%s: error = %v, want it to name %q", tt.name, err, tt.wantErr)
		}
	}
}

// TestNewProposalFiles: the proposal lists each plan file's phase, name and
// change after daemon_hold, omits files when there are none, and refuses a
// file whose phase, change or name is not one it may carry (gt-ae1jx1).
func TestNewProposalFiles(t *testing.T) {
	t.Parallel()
	const files = `"files":[{"phase":"policy","name":"namespace-gt.yaml","change":"none"},{"phase":"workloads","name":"daemon-deployment.yaml","change":"spec"}]`
	head := `{"act":"apply-plan","cluster":"control","plan_sha256":"` + goodSHA + `","phases":["policy","workloads"],"versions":{"controller":"v1","openshell":"v2"}`
	base := Plan{Cluster: ClusterControl, SHA256: goodSHA, Phases: []string{"policy", "workloads"}, Versions: map[string]string{"controller": "v1", "openshell": "v2"}}
	idOf := func(body []byte) string { sum := sha256.Sum256(body); return hex.EncodeToString(sum[:])[:12] }
	t.Run("files are written last, after daemon_hold", func(t *testing.T) {
		t.Parallel()
		plan := withPlan(base, func(p *Plan) {
			p.Files = []PlanFile{{Phase: "policy", Name: "namespace-gt.yaml", Change: "none"}, {Phase: "workloads", Name: "daemon-deployment.yaml", Change: "spec"}}
		})
		body, id, err := NewProposal(plan)
		if err != nil {
			t.Fatalf("NewProposal: %v", err)
		}
		if want := head + `,` + files + `}`; string(body) != want {
			t.Errorf("proposal = %s, want %s", body, want)
		}
		if wantID := idOf(body); id != wantID {
			t.Errorf("id = %q, want %q", id, wantID)
		}
		held, _, err := NewProposal(withPlan(plan, func(p *Plan) { p.DaemonHold = "hold the daemon" }))
		if err != nil {
			t.Fatalf("NewProposal under a hold: %v", err)
		}
		if want := head + `,"daemon_hold":"hold the daemon",` + files + `}`; string(held) != want {
			t.Errorf("proposal under a hold = %s, want %s", held, want)
		}
	})
	t.Run("no files encodes and ids as before", func(t *testing.T) {
		t.Parallel()
		want := head + `}`
		wantID := idOf([]byte(want))
		for _, planFiles := range [][]PlanFile{nil, {}} {
			body, id, err := NewProposal(withPlan(base, func(p *Plan) { p.Files = planFiles }))
			if err != nil {
				t.Fatalf("NewProposal: %v", err)
			}
			if string(body) != want || id != wantID {
				t.Errorf("NewProposal with %#v = %s id %q, want %s id %q", planFiles, body, id, want, wantID)
			}
		}
	})
	t.Run("every allowed change class is accepted", func(t *testing.T) {
		t.Parallel()
		for _, change := range []string{"none", "annotation-only", "spec"} {
			plan := Plan{Cluster: ClusterControl, SHA256: goodSHA, Phases: []string{"policy"}, Files: []PlanFile{{Phase: "policy", Name: "x.yaml", Change: change}}}
			if _, _, err := NewProposal(plan); err != nil {
				t.Errorf("NewProposal refused change %q: %v", change, err)
			}
		}
	})
	t.Run("each invalid file is refused with no bytes or id", func(t *testing.T) {
		t.Parallel()
		for _, tt := range []struct {
			name    string
			phases  []string
			file    PlanFile
			wantErr string
		}{
			{"a phase the plan cannot carry", []string{"policy", "workloads"}, PlanFile{Phase: "secrets", Name: "x.yaml", Change: "none"}, "not one of the plan's phases"},
			{"a phase the plan drops", []string{"policy"}, PlanFile{Phase: "workloads", Name: "x.yaml", Change: "none"}, "not one of the plan's phases"},
			{"an empty change", []string{"policy", "workloads"}, PlanFile{Phase: "policy", Name: "x.yaml", Change: ""}, `not one of ["none" "annotation-only" "spec"]`},
			{"an unknown change", []string{"policy", "workloads"}, PlanFile{Phase: "policy", Name: "x.yaml", Change: "rollback"}, `not one of ["none" "annotation-only" "spec"]`},
			{"an empty name", []string{"policy", "workloads"}, PlanFile{Phase: "policy", Name: "", Change: "none"}, "has no name"},
			{"a name over 200 bytes", []string{"policy", "workloads"}, PlanFile{Phase: "policy", Name: strings.Repeat("a", 201), Change: "none"}, "201 bytes, over the 200-byte limit"},
			{"a name with a control byte", []string{"policy", "workloads"}, PlanFile{Phase: "policy", Name: "a\x1fb.yaml", Change: "none"}, "outside 0x20-0x7e"},
			{"a name with a DEL byte", []string{"policy", "workloads"}, PlanFile{Phase: "policy", Name: "a\x7fb.yaml", Change: "none"}, "outside 0x20-0x7e"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				plan := Plan{Cluster: ClusterControl, SHA256: goodSHA, Phases: tt.phases, Files: []PlanFile{tt.file}}
				body, id, err := NewProposal(plan)
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("NewProposal(%+v) = %s, %q, %v; want an error naming %q", plan, body, id, err, tt.wantErr)
				}
				if body != nil || id != "" {
					t.Errorf("NewProposal returned bytes %s and id %q with its error, want neither", body, id)
				}
			})
		}
	})
}

// withPlan copies p and applies change to the copy, so a row cannot leak its
// edit into another.
func withPlan(p Plan, change func(*Plan)) Plan {
	change(&p)
	return p
}

func TestClusterApprovalProposalEmpty(t *testing.T) {
	t.Parallel()
	body, _, err := NewProposal(Plan{Cluster: ClusterGTSbx, SHA256: goodSHA, Phases: []string{"workloads"}})
	if err != nil {
		t.Fatalf("NewProposal: %v", err)
	}
	wantBody := `{"act":"apply-plan","cluster":"gt-sbx","plan_sha256":"` + goodSHA + `","phases":["workloads"],"versions":{}}`
	if string(body) != wantBody {
		t.Errorf("proposal = %s, want %s", body, wantBody)
	}
}

//go:build integration

package tiersweep

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// shardFixtureGoMod and shardFixtureTest are the fixture package
// TestIntegrationShardBinary builds and runs as two shards. TestPrintsJSON
// prints a JSON object line, and TestArgsJoined fails when any argument of its
// own process is a bare value, the shape the shard command must never pass
// (gt-lzwyc8).
const shardFixtureGoMod = `module example.test/fixture

go 1.21
`

const shardFixtureTest = `package fixture

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestPrintsJSON(t *testing.T) { fmt.Println("{\"fixture\":\"printed\"}") }

func TestArgsJoined(t *testing.T) {
	for _, a := range os.Args[1:] {
		if !strings.HasPrefix(a, "-") {
			t.Fatalf("process argument %q is a bare value, not joined to its flag", a)
		}
	}
}
`

// TestIntegrationShardBinary runs a real test binary as two shards: the shard
// command's joined flags and its test2json event stream are exercised by a real
// process, not a fake that writes the events itself (gt-lzwyc8, gt-d7ngi0).
func TestIntegrationShardBinary(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"fixture/fixture.go":      "package fixture\n",
		"fixture/fixture_test.go": shardFixtureTest,
		"go.mod":                  shardFixtureGoMod,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	var stderr bytes.Buffer
	r := &Runner{
		Exec:    ProcessExec,
		LogDir:  t.TempDir(),
		Timeout: "2m",
		Stderr:  &stderr,
		Shards:  map[string]int{fixturePkg: 2},
	}
	counts := r.Tier(TierIntegration, ".", nil, nil, []string{fixturePkg})
	if counts.Passed != 1 || counts.Failed != 0 {
		t.Fatalf("counts = %+v, want the fixture package passed; stderr:\n%s", counts, stderr.String())
	}
	log := readShardLog(t, r.LogDir)
	for _, name := range []string{"TestPrintsJSON", "TestArgsJoined"} {
		if !strings.Contains(log, "--- PASS: "+name) {
			t.Errorf("log lacks %q, want every listed test counted as run:\n%s", "--- PASS: "+name, log)
		}
	}
	if !strings.Contains(log, shardPrinted) {
		t.Errorf("log lacks the printed JSON line %q, want the stream to carry it:\n%s", shardPrinted, log)
	}
}

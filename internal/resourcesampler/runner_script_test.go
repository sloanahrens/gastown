package resourcesampler

import "testing"

func TestRunnerCgroupScript(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{"memory.current": "1073741824\n", "memory.peak": "2147483648\n", "memory.max": "1073741824\n", "memory.stat": "anon 536870912\n", "cpu.stat": "usage_usec 4567890\n"}
	var script, output []byte
	for _, name := range RunnerCgroupFiles {
		script = append(script, "printf '@@ "+name+" @@\\n'; cat /sys/fs/cgroup/"+name+"\n"...)
		output = append(output, "@@ "+name+" @@\n"+bodies[name]...)
	}
	script = append(script, "printf '@@ end @@\\n'"...)
	output = append(output, "@@ end @@\n"...)
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "script prints each file in order under its marker then the end marker", run: func(t *testing.T) {
			if RunnerCgroupScript != string(script) {
				t.Fatalf("RunnerCgroupScript = %q; want %q", RunnerCgroupScript, string(script))
			}
		}},
		{name: "script output parses", run: func(t *testing.T) {
			if _, err := ParseRunnerCgroup(string(output)); err != nil {
				t.Fatalf("ParseRunnerCgroup returned %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { t.Parallel(); tc.run(t) })
	}
}

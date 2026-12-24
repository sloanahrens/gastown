package resourcesampler

// RunnerCgroupScript is the POSIX sh script one exec runs inside a runner container to print each file of RunnerCgroupFiles in order under its "@@ <name> @@" marker, ending with "@@ end @@".
const RunnerCgroupScript = `printf '@@ memory.current @@\n'; cat /sys/fs/cgroup/memory.current
printf '@@ memory.peak @@\n'; cat /sys/fs/cgroup/memory.peak
printf '@@ memory.max @@\n'; cat /sys/fs/cgroup/memory.max
printf '@@ memory.stat @@\n'; cat /sys/fs/cgroup/memory.stat
printf '@@ cpu.stat @@\n'; cat /sys/fs/cgroup/cpu.stat
printf '@@ end @@\n'`

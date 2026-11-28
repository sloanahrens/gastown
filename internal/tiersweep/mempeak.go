package tiersweep

import (
	"fmt"
	"path/filepath"
)

// ReadMemoryUse returns the sum of dir/memory.stat's anon and shmem lines in bytes, the memory the kernel cannot drop to make room; file cache is left out. A file that cannot be read, a missing anon or shmem line and a value that is not a count are errors naming the file, and 0 is returned.
func ReadMemoryUse(readFile func(string) ([]byte, error), dir string) (int64, error) {
	path := filepath.Join(dir, "memory.stat")
	data, err := readFile(path)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	anon, err := cgroupCount(string(data), path, "anon", "bytes")
	if err != nil {
		return 0, err
	}
	shmem, err := cgroupCount(string(data), path, "shmem", "bytes")
	if err != nil {
		return 0, err
	}
	return anon + shmem, nil
}

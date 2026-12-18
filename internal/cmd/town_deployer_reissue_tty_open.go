package cmd

import (
	"io"
	"os"
)

// openTTYAt opens path for reading and writing, returning the open error unchanged.
func openTTYAt(path string) (io.ReadWriteCloser, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	return f, nil
}

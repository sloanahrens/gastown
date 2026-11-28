package builtbinary

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

var elf, machO = []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}, []byte{0xcf, 0xfa, 0xed, 0xfe, 0x07, 0, 0, 1}

// stub is a Reader over a fixed listing that records every blob read.
type stub struct {
	files            []git.AddedFile
	blobs            map[string][]byte
	listErr, readErr error
	reads            []string
}

func (s *stub) add(path string, data []byte) {
	s.files = append(s.files, git.AddedFile{Path: path, Blob: path})
	s.blobs[path] = data
}
func (s *stub) AddedFiles(base, head string) ([]git.AddedFile, error) { return s.files, s.listErr }
func (s *stub) BlobBytes(blob string) ([]byte, error) {
	s.reads = append(s.reads, blob)
	if s.readErr != nil {
		return nil, s.readErr
	}
	return s.blobs[blob], nil
}
func TestFind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		add  func(*stub)
		want []string
		read bool
	}{
		{"ELF with no extension at the root", func(s *stub) { s.add("tool", elf) }, []string{"tool"}, true},
		{"Mach-O named like a text file", func(s *stub) { s.add("docs/notes.txt", machO) }, []string{"docs/notes.txt"}, true},
		{"PE named like an image", func(s *stub) { s.add("assets/logo.png", append([]byte("MZ\x90\x00"), make([]byte, 58)...)) }, []string{"assets/logo.png"}, true},
		{"text file", func(s *stub) { s.add("main.go", []byte("package main\n")) }, nil, true},
		{"text starting MZ without a zero byte", func(s *stub) { s.add("fake.exe", []byte("MZ text")) }, nil, true},
		{"image", func(s *stub) { s.add("logo.png", []byte("\x89PNG\r\n\x1a\n")) }, nil, true},
		{"empty file", func(s *stub) { s.add("empty", nil) }, nil, true},
		{"ELF under testdata", func(s *stub) { s.add("internal/foo/testdata/tool", elf) }, nil, false},
		{"Mach-O under nested testdata", func(s *stub) { s.add("testdata/helper", machO) }, nil, false},
		{"paths sorted and unrepeated", func(s *stub) { s.add("z", elf); s.add("a", elf); s.add("a", elf) }, []string{"a", "z"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &stub{blobs: map[string][]byte{}}
			tc.add(s)
			got, err := Find(s, "main", "HEAD")
			if err != nil {
				t.Fatalf("Find: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Find = %q, want %q", got, tc.want)
			}
			if read := len(s.reads) > 0; read != tc.read {
				t.Errorf("blob read = %v, want %v", read, tc.read)
			}
		})
	}
}

func TestFindFailsWithoutList(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		stub *stub
		path string
	}{
		{"listing fails", &stub{listErr: errors.New("listing failed")}, ""},
		{"blob read fails", &stub{files: []git.AddedFile{{Path: "bin/tool", Blob: "b1"}}, readErr: errors.New("read failed")}, "bin/tool"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Find(tc.stub, "main", "HEAD")
			if err == nil || got != nil {
				t.Fatalf("Find = %q, %v; want an error and no list", got, err)
			}
			if tc.path != "" && !strings.Contains(err.Error(), `"`+tc.path+`"`) {
				t.Errorf("error %q does not quote %q", err, tc.path)
			}
		})
	}
}
func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

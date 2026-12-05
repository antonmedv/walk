package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestListOrdering(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"c-folder", "B-folder"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a-file", "Z-file", "ς-z.txt", "Σ-a.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name                  string
		ignoreCase            bool
		groupDirectoriesFirst bool
		want                  []string
	}{
		{
			name: "default case-sensitive order",
			want: []string{"B-folder", "Z-file", "a-file", "c-folder", "Σ-a.txt", "ς-z.txt"},
		},
		{
			name:       "ignore case",
			ignoreCase: true,
			want:       []string{"a-file", "B-folder", "c-folder", "Z-file", "Σ-a.txt", "ς-z.txt"},
		},
		{
			name:                  "directories first",
			groupDirectoriesFirst: true,
			want:                  []string{"B-folder", "c-folder", "Z-file", "a-file", "Σ-a.txt", "ς-z.txt"},
		},
		{
			name:                  "directories first ignoring case",
			ignoreCase:            true,
			groupDirectoriesFirst: true,
			want:                  []string{"B-folder", "c-folder", "a-file", "Z-file", "Σ-a.txt", "ς-z.txt"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := &model{
				path:                  dir,
				sortIgnoreCase:        test.ignoreCase,
				groupDirectoriesFirst: test.groupDirectoriesFirst,
			}
			m.list()
			if m.err != nil {
				t.Fatal(m.err)
			}
			got := make([]string, 0, len(m.files))
			for _, file := range m.files {
				got = append(got, file.Name())
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("list order = %v, want %v", got, test.want)
			}
		})
	}
}

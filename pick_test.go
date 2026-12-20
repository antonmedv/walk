package main

import (
	"os"
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestPickModeReturnsFileAfterNavigating(t *testing.T) {
	initStyles()
	dir := t.TempDir()
	subdir := filepath.Join(dir, "sub directory")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(subdir, "selected file.txt")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	m := &model{
		path:       dir,
		pickMode:   true,
		termWidth:  80,
		termHeight: 24,
		positions:  make(map[string]position),
	}
	m.list()
	m.View()

	enter := tea.KeyMsg{Type: tea.KeyEnter}
	_, cmd := m.Update(enter)
	if m.path != subdir || m.quitting || cmd != nil || m.exitPath() != "" {
		t.Fatalf("Enter on a directory should navigate without selecting: path %q, quitting %t, output %q",
			m.path, m.quitting, m.exitPath())
	}
	m.View()

	_, cmd = m.Update(enter)
	if !m.quitting || m.exitCode != 0 || cmd == nil {
		t.Fatalf("Enter on a file in pick mode should exit successfully: quitting %t, exit code %d",
			m.quitting, m.exitCode)
	}
	if msg := cmd(); msg != tea.Quit() {
		t.Fatalf("expected quit command, got %T", msg)
	}
	if got := m.exitPath(); got != file {
		t.Fatalf("selected path = %q, want %q", got, file)
	}
}

func TestExitWithoutPicking(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name     string
		msg      tea.KeyMsg
		pickMode bool
		wantPath string
		wantCode int
	}{
		{"normal Esc", tea.KeyMsg{Type: tea.KeyEsc}, false, dir, 0},
		{"normal Ctrl+C", tea.KeyMsg{Type: tea.KeyCtrlC}, false, "", 2},
		{"pick Esc", tea.KeyMsg{Type: tea.KeyEsc}, true, "", 0},
		{"pick q", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}}, true, "", 0},
		{"pick Ctrl+C", tea.KeyMsg{Type: tea.KeyCtrlC}, true, "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &model{path: dir, pickMode: tc.pickMode}
			m.Update(tc.msg)
			if got := m.exitPath(); got != tc.wantPath || m.exitCode != tc.wantCode || !m.quitting {
				t.Fatalf("output %q, exit code %d, quitting %t; want %q, %d, true",
					got, m.exitCode, m.quitting, tc.wantPath, tc.wantCode)
			}
		})
	}
}

package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	. "strings"
	"time"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/quick"
	"github.com/antonmedv/clipboard"
	"github.com/antonmedv/walk/util"
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
	"github.com/mattn/go-runewidth"
	"github.com/muesli/termenv"
	"github.com/sahilm/fuzzy"
)

var Version = "v1.14.0"

const separator = "    " // Separator between columns.

var (
	fileSeparator  = string(filepath.Separator)
	showIcons      = false
	dirOnly        = false
	fuzzyByDefault = false
	withBorder     = false
	withHighlight  = true
	strlen         = runewidth.StringWidth
)

func main() {
	startPath, err := os.Getwd()
	if err != nil {
		panic(err)
	}

	if s, ok := os.LookupEnv("WALK_OPEN_WITH"); ok {
		parseOpenWith(s)
	}

	if color, ok := os.LookupEnv("WALK_MAIN_COLOR"); ok {
		mainColor = lipgloss.Color(color)
	}

	if _, ok := os.LookupEnv("WALK_NO_HIGHLIGHT"); ok {
		withHighlight = false
	}

	initStyles()

	m := &model{
		termWidth:     80,
		termHeight:    60,
		positions:     make(map[string]position),
		selectedFiles: util.NewSet[string](),
	}

	if statusBar, ok := os.LookupEnv("WALK_STATUS_BAR"); ok {
		m.statusBar = compile(statusBar)
	}

	argsWithoutFlags := make([]string, 0)
	for i := 1; i < len(os.Args); i++ {
		if os.Args[i] == "--help" || os.Args[1] == "-h" {
			usage(os.Stderr, true)
			os.Exit(1)
		}
		if os.Args[i] == "--version" || os.Args[1] == "-v" {
			fmt.Printf("%s\n", Version)
			os.Exit(0)
		}
		if os.Args[i] == "--icons" {
			showIcons = true
			parseIcons()
			continue
		}
		if os.Args[i] == "--dir-only" {
			dirOnly = true
			continue
		}
		if os.Args[i] == "--preview" {
			m.previewMode = true
			continue
		}
		if os.Args[i] == "--fuzzy" {
			fuzzyByDefault = true
			continue
		}
		if os.Args[i] == "--hide-hidden" {
			m.hideHidden = true
			continue
		}
		if os.Args[i] == "--with-border" {
			withBorder = true
			continue
		}
		argsWithoutFlags = append(argsWithoutFlags, os.Args[i])
	}

	if len(argsWithoutFlags) > 0 {
		startPath, err = filepath.Abs(argsWithoutFlags[0])
		if err != nil {
			panic(err)
		}
	}

	output := termenv.NewOutput(os.Stderr)
	lipgloss.SetColorProfile(output.ColorProfile())

	m.path = startPath
	m.list()

	opts := []tea.ProgramOption{
		tea.WithOutput(os.Stderr),
	}
	if m.previewMode {
		opts = append(opts, tea.WithAltScreen())
	}

	p := tea.NewProgram(m, opts...)
	lastM, err := p.Run()
	if err != nil {
		panic(err)
	}

	m = lastM.(*model)
	if m.exitCode == 0 {
		fmt.Println(m.path) // Write to cd.
	}

	os.Exit(m.exitCode)
}

type model struct {
	path                  string              // Current dir path we are looking at.
	files                 []fs.DirEntry       // Files we are looking at.
	err                   error               // Error while listing files.
	c, r                  int                 // Selector position in columns and rows.
	columns, rows         int                 // Displayed amount of rows and columns.
	termWidth, termHeight int                 // Terminal size.
	offset                int                 // Scroll position.
	positions             map[string]position // Map of cursor positions per path.
	search                string              // Type to select files with this value.
	searchMode            bool                // Whether type-to-select is active.
	searchId              int                 // Search id to indicate what search we are currently on.
	matchedIndexes        []int               // List of char found indexes.
	prevName              string              // Base name of previous directory before "up".
	findPrevName          bool                // On View(), set c&r to point to prevName.
	exitCode              int                 // Exit code.
	previewMode           bool                // Whether preview is active.
	previewContent        string              // Content of preview.
	deleteCurrentFile     bool                // Whether to delete current file.
	toBeDeleted           []toDelete          // Map of files to be deleted.
	yankedFilePath        string              // Path of yanked file for pasting
	yankedFileDisplay     string              // Show yank confirmation message
	pastedFilePath        string              // Show paste success message
	pasteError            string              // Show paste error message
	hideHidden            bool                // Hide hidden files
	showHelp              bool                // Show help
	statusBar             *vm.Program         // Status bar program.
	quitting              bool                // Whether we are quitting the program.
	selectedFiles         *util.Set[string]   // List of files that have been selected
}

type position struct {
	c, r   int
	offset int
}

type toDelete struct {
	path string
	at   time.Time
}

type (
	clearSearchMsg int
	toBeDeletedMsg int
)

func (m *model) Init() tea.Cmd {
	return nil
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.termWidth = msg.Width
		m.termHeight = msg.Height
		if m.termHeight < 3 {
			m.termHeight = 3
		}
		// Reset position history as c&r changes.
		m.positions = make(map[string]position)
		// Keep cursor at same place.
		fileName, ok := m.currentFileName()
		if ok {
			m.prevName = fileName
			m.findPrevName = true
		}
		// Also, m.c&r no longer point to the correct indexes.
		m.c = 0
		m.r = 0
		return m, nil

	case tea.KeyMsg:
		// Make undo work even if we are in fuzzy mode.
		if key.Matches(msg, keyUndo) && len(m.toBeDeleted) > 0 {
			m.selectedFiles.Clear()
			m.toBeDeleted = m.toBeDeleted[:0]
			m.list()
			m.previewContent = ""
			return m, nil
		}

		if fuzzyByDefault {
			if key.Matches(msg, keyBack) {
				m.selectedFiles.Clear()
				if len(m.search) > 0 {
					m.search = m.search[:strlen(m.search)-1]
					return m, nil
				}
			} else if msg.Type == tea.KeyRunes {
				m.updateSearch(msg)
				// Save search id to clear only current search after delay.
				// User may have already started typing next search.
				m.searchId++
				searchId := m.searchId
				return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg {
					return clearSearchMsg(searchId)
				})
			}
		} else if m.searchMode {
			if key.Matches(msg, keySearch) {
				m.searchMode = false
				return m, nil
			} else if key.Matches(msg, keyBack) {
				m.selectedFiles.Clear()
				if len(m.search) > 0 {
					m.search = m.search[:strlen(m.search)-1]
				} else {
					m.searchMode = false
				}
				return m, nil
			} else if msg.Type == tea.KeyRunes {
				m.updateSearch(msg)
				return m, nil
			}
		}

		switch {
		case key.Matches(msg, keyForceQuit):
			m.quitting = true
			m.exitCode = 2
			m.dontDoPendingDeletions()
			return m, tea.Quit

		case key.Matches(msg, keyQuit, keyQuitQ):
			m.quitting = true
			m.exitCode = 0
			m.performPendingDeletions()
			return m, tea.Quit

		case key.Matches(msg, keyOpen):
			m.selectedFiles.Clear()
			m.search = ""
			m.searchMode = false
			filePath, ok := m.filePath()
			if !ok {
				return m, nil
			}
			if fi := fileInfo(filePath); fi.IsDir() {
				// Enter subdirectory.
				m.path = filePath
				if p, ok := m.positions[m.path]; ok {
					m.c = p.c
					m.r = p.r
					m.offset = p.offset
				} else {
					m.c = 0
					m.r = 0
					m.offset = 0
				}
				m.list()
			} else {
				// Open file. This will block until complete.
				return m, m.open()
			}

		case key.Matches(msg, keyBack):
			m.selectedFiles.Clear()
			m.search = ""
			m.searchMode = false
			m.prevName = filepath.Base(m.path)
			m.path = filepath.Join(m.path, "..")
			if p, ok := m.positions[m.path]; ok {
				m.c = p.c
				m.r = p.r
				m.offset = p.offset
			} else {
				m.findPrevName = true
			}
			m.list()
			return m, nil

		case key.Matches(msg, keyTop, keyPageUp, keyVimTop):
			m.moveTop()

		case key.Matches(msg, keyBottom, keyPageDown, keyVimBottom):
			m.moveBottom()

		case key.Matches(msg, keyLeftmost):
			m.moveLeftmost()

		case key.Matches(msg, keyRightmost):
			m.moveRightmost()

		case key.Matches(msg, keyHome):
			m.moveStart()

		case key.Matches(msg, keyEnd):
			m.moveEnd()

		case key.Matches(msg, keyUp):
			m.moveUp()

		case key.Matches(msg, keyDown):
			m.moveDown()

		case key.Matches(msg, keyLeft):
			m.moveLeft()

		case key.Matches(msg, keyRight):
			m.moveRight()

		case key.Matches(msg, keySearch):
			m.searchMode = true
			m.searchId++
			m.search = ""

		case key.Matches(msg, keyPreview):
			m.previewMode = !m.previewMode
			// Reset position history as c&r changes.
			m.positions = make(map[string]position)
			// Keep cursor at same place.
			fileName, ok := m.currentFileName()
			if !ok {
				return m, nil
			}
			m.prevName = fileName
			m.findPrevName = true

			if m.previewMode {
				return m, tea.EnterAltScreen
			} else {
				m.previewContent = ""
				return m, tea.ExitAltScreen
			}

		case key.Matches(msg, keyDelete, keyFnDelete):
			if m.selectedFiles.Size() == 0 { // Delete file under cursor
				filePathToDelete, ok := m.filePath()
				if ok {
					if m.deleteCurrentFile {
						m.deleteCurrentFile = false
						m.toBeDeleted = append(m.toBeDeleted, toDelete{
							path: filePathToDelete,
							at:   time.Now().Add(6 * time.Second),
						})
						m.list()
						m.previewContent = ""
						return m, tea.Tick(time.Second, func(time.Time) tea.Msg {
							return toBeDeletedMsg(0)
						})
					} else {
						m.deleteCurrentFile = true
					}
				}
			} else { // Delete selected files
				filesToDelete := make([]toDelete, m.selectedFiles.Size())
				for i, fileName := range m.selectedFiles.ToList() {
					filesToDelete[i] = toDelete{path.Join(m.path, fileName), time.Now().Add(6 * time.Second)}
				}
				m.toBeDeleted = append(m.toBeDeleted, filesToDelete...)
				m.list()
				m.previewContent = ""
				return m, tea.Tick(time.Second, func(time.Time) tea.Msg {
					return toBeDeletedMsg(0)
				})
			}
			return m, nil

		// Select file under the cursor. Used for deleting multiple files.
		case key.Matches(msg, keySelect):
			filePathToSelect, ok := m.currentFile()
			if ok {
				fileName := filePathToSelect.Name()
				if !m.selectedFiles.IsPresent(fileName) {
					m.selectedFiles.Add(fileName)
				} else {
					m.selectedFiles.Remove(fileName)
				}
			}
			return m, nil

		// Clear all selected files.
		case key.Matches(msg, keyClearSelection):
			m.selectedFiles.Clear()
			return m, nil

		case key.Matches(msg, keyYank):
			filePath, ok := m.filePath()
			if ok {
				clipboard.WriteAll(filePath)
				m.yankedFilePath = filePath
				m.yankedFileDisplay = filePath
				m.updateOffset()
			}
			return m, nil

		case key.Matches(msg, keyPaste):
			if m.yankedFilePath != "" {
				destDir := m.path
				baseName := filepath.Base(m.yankedFilePath)
				destPath := filepath.Join(destDir, baseName)

				// Don't paste if file already exists
				if _, err := os.Stat(destPath); err == nil {
					m.pasteError = "file already exists"
				} else {
					err := m.pasteFile(m.yankedFilePath, destPath)
					if err != nil {
						m.pasteError = err.Error()
					} else {
						m.pastedFilePath = baseName
						m.list() // Refresh file list
					}
				}
				m.updateOffset()
			}
			return m, nil

		case key.Matches(msg, keyHelp):
			m.showHelp = !m.showHelp
			return m, nil

		case key.Matches(msg, keyHidden):
			m.hideHidden = !m.hideHidden
			m.list()

		} // End of switch statement for key presses.

		m.deleteCurrentFile = false
		m.showHelp = false
		m.yankedFileDisplay = ""
		m.pastedFilePath = ""
		m.pasteError = ""
		m.updateOffset()
		m.saveCursorPosition()

	case clearSearchMsg:
		if m.searchId == int(msg) {
			m.search = ""
			m.searchMode = false
		}

	case toBeDeletedMsg:
		filesToDelete := make([]toDelete, 0)
		for _, td := range m.toBeDeleted {
			if td.at.After(time.Now()) {
				filesToDelete = append(filesToDelete, td)
			} else {
				remove(td.path)
			}
		}
		m.toBeDeleted = filesToDelete
		if len(m.toBeDeleted) > 0 {
			return m, tea.Tick(time.Second, func(time.Time) tea.Msg {
				return toBeDeletedMsg(0)
			})
		}
	}

	return m, nil
}

func (m *model) updateSearch(msg tea.KeyMsg) {
	m.search += string(msg.Runes)
	names := make([]string, len(m.files))
	for i, fi := range m.files {
		names[i] = fi.Name()
	}
	matches := fuzzy.Find(m.search, names)
	if len(matches) > 0 {
		m.matchedIndexes = matches[0].MatchedIndexes
		index := matches[0].Index
		m.c = index / m.rows
		m.r = index % m.rows
	}
	m.updateOffset()
	m.saveCursorPosition()
}

func (m *model) View() string {
	if m.showHelp {
		out := &Builder{}
		out.WriteString(bar.Render("help") + "\n\n")
		usage(out, false)
		return out.String()
	}

	width := m.termWidth
	if m.previewMode {
		width = m.termWidth / 2
	}
	height := m.listHeight()

	var names [][]string

	names, m.rows, m.columns = wrap(m.files, width, height, func(name string, i, j int) {
		if m.findPrevName && m.prevName == name {
			m.c = i
			m.r = j
		}
	})

	// If the cursor is out of range (e.g. after hiding files or deleting
	// the last one), move it to the last file.
	if n := len(m.files); n > 0 && m.rows > 0 {
		if m.r >= m.rows || m.c >= m.columns || m.c*m.rows+m.r >= n {
			m.c = (n - 1) / m.rows
			m.r = (n - 1) % m.rows
			m.updateOffset()
		}
	}

	// If we need to select previous directory on "up".
	if m.findPrevName {
		m.findPrevName = false
		m.updateOffset()
		m.saveCursorPosition()
	}

	// After we have updated offset and saved cursor position, we can
	// preview currently selected file.
	m.preview()

	// Get output rows width before coloring.
	outputWidth := strlen(path.Base(m.path)) // Use current dir name as default.
	if m.previewMode {
		row := make([]string, m.columns)
		for i := 0; i < m.columns; i++ {
			if len(names[i]) > 0 {
				row[i] = names[i][0]
			} else {
				outputWidth = width
			}
		}
		outputWidth = max(outputWidth, strlen(Join(row, separator)))
	} else {
		outputWidth = width
	}

	// Let's add colors to file names.
	output := make([]string, m.rows)
	for j := 0; j < m.rows; j++ {
		row := make([]string, m.columns)
		for i := 0; i < m.columns; i++ {
			name := sanitize(names[i][j])
			focused := i == m.c && j == m.r
			selected := m.selectedFiles != nil && m.selectedFiles.IsPresent(name)

			switch {
			case focused && selected:
				row[i] = selectedFocused.Render(names[i][j])
			case focused && m.deleteCurrentFile:
				row[i] = danger.Render(names[i][j])
			case focused:
				row[i] = cursor.Render(names[i][j])
			case selected:
				row[i] = selectedUnfocused.Render(names[i][j])
			default:
				row[i] = names[i][j]
			}
		}
		output[j] = Join(row, separator)
	}

	if len(output) >= m.offset+height {
		output = output[m.offset : m.offset+height]
	}

	// Preview pane.
	fileName, _ := m.currentFileName()
	previewPane := bar.Render(fileName) + "\n"
	previewPane += m.previewContent

	// Location bar (grey).
	location := m.path
	if userHomeDir, err := os.UserHomeDir(); err == nil {
		location = Replace(m.path, userHomeDir, "~", 1)
	}
	if runtime.GOOS == "windows" {
		location = ReplaceAll(Replace(location, "\\/", fileSeparator, 1), "/", fileSeparator)
	}

	// Filter bar (green).
	filter := ""
	if m.searchMode || fuzzyByDefault {
		filter = fileSeparator + m.search

		// If fuzzy is on and search is empty, don't show filter.
		if fuzzyByDefault && m.search == "" {
			filter = ""
		}
	}
	barLen := strlen(location) + strlen(filter)
	if barLen > outputWidth {
		location = location[min(barLen-outputWidth, strlen(location)):]
	}
	barStr := bar.Render(location) + search.Render(filter)

	main := barStr + "\n" + Join(output, "\n")

	if m.err != nil {
		main = barStr + "\n" + warning.Render(m.err.Error())
	} else if len(m.files) == 0 {
		main = barStr + "\n" + warning.Render("No files")
	}

	if m.showStatusBar() {
		// Only show one status bar.
		// TODO: Show most recent status bar.
		if len(m.toBeDeleted) > 0 {
			toDelete := m.toBeDeleted[len(m.toBeDeleted)-1]
			timeLeft := int(toDelete.at.Sub(time.Now()).Seconds()) // All selected files will have the same `at` time
			deleteBar := fmt.Sprintf("%v deleted. (u)ndo %v", path.Base(toDelete.path), timeLeft)
			if len(m.toBeDeleted) > 1 { // Delete selected files
				deleteBar = fmt.Sprintf("%d files deleted. (u)ndo %v", len(m.toBeDeleted), timeLeft)
			}
			main += "\n" + danger.Render(deleteBar)
		} else if m.pasteError != "" {
			pasteBar := fmt.Sprintf("paste error: %v", m.pasteError)
			main += "\n" + warning.Render(pasteBar)
		} else if m.pastedFilePath != "" {
			pasteBar := fmt.Sprintf("pasted: %v", m.pastedFilePath)
			main += "\n" + bar.Render(pasteBar)
		} else if m.yankedFileDisplay != "" {
			yankBar := fmt.Sprintf("copied: %v", m.yankedFileDisplay)
			main += "\n" + bar.Render(yankBar)
		} else if m.statusBar != nil {
			f, ok := m.currentFile()
			if ok {
				env := Env{
					Files:       m.files,
					CurrentFile: f,
				}
				statusBar, err := expr.Run(m.statusBar, env)
				if err != nil {
					main += "\n" + err.Error()
				} else {
					main += "\n" + bar.Render(fmt.Sprintf("%v", statusBar))
				}
			}
		}
	}

	view := main
	if m.previewMode {
		previewStyle := previewPlain
		if withBorder {
			previewStyle = previewSplit
		}
		view = lipgloss.JoinHorizontal(
			lipgloss.Top,
			main,
			previewStyle.
				MaxHeight(m.termHeight).
				Render(previewPane),
		)
	}

	if m.quitting {
		view += "\n" // Keep the last line from disappearing.
	}

	return view
}

func (m *model) moveUp() {
	m.r--
	if m.r < 0 {
		m.r = m.rows - 1
		m.c--
	}
	if m.c < 0 {
		m.r = m.rows - 1 - (m.columns*m.rows - len(m.files))
		m.c = m.columns - 1
	}
}

func (m *model) moveDown() {
	m.r++
	if m.r >= m.rows {
		m.r = 0
		m.c++
	}
	if m.c >= m.columns {
		m.c = 0
	}
	if m.c == m.columns-1 && (m.columns-1)*m.rows+m.r >= len(m.files) {
		m.r = 0
		m.c = 0
	}
}

func (m *model) moveLeft() {
	m.c--
	if m.c < 0 {
		m.c = m.columns - 1
	}
	if m.c == m.columns-1 && (m.columns-1)*m.rows+m.r >= len(m.files) {
		m.r = m.rows - 1 - (m.columns*m.rows - len(m.files))
		m.c = m.columns - 1
	}
}

func (m *model) moveRight() {
	m.c++
	if m.c >= m.columns {
		m.c = 0
	}
	if m.c == m.columns-1 && (m.columns-1)*m.rows+m.r >= len(m.files) {
		m.r = m.rows - 1 - (m.columns*m.rows - len(m.files))
		m.c = m.columns - 1
	}
}

func (m *model) moveTop() {
	m.r = 0
}

func (m *model) moveBottom() {
	m.r = m.rows - 1
	if m.c == m.columns-1 && (m.columns-1)*m.rows+m.r >= len(m.files) {
		m.r = m.rows - 1 - (m.columns*m.rows - len(m.files))
	}
}

func (m *model) moveLeftmost() {
	m.c = 0
}

func (m *model) moveRightmost() {
	m.c = m.columns - 1
	if (m.columns-1)*m.rows+m.r >= len(m.files) {
		m.r = m.rows - 1 - (m.columns*m.rows - len(m.files))
	}
}

func (m *model) moveStart() {
	m.moveLeftmost()
	m.moveTop()
}

func (m *model) moveEnd() {
	m.moveRightmost()
	m.moveBottom()
}

func (m *model) list() {
	m.files = nil

	// ReadDir already returns files and dirs sorted by filename.
	files, err := os.ReadDir(m.path)
	if err != nil {
		m.err = err
		return
	} else {
		m.err = nil
	}

OUTER:
	for _, file := range files {
		if m.hideHidden && HasPrefix(file.Name(), ".") {
			continue
		}
		if dirOnly && !file.IsDir() {
			continue
		}
		for _, toDelete := range m.toBeDeleted {
			if path.Join(m.path, file.Name()) == toDelete.path {
				continue OUTER
			}
		}
		m.files = append(m.files, file)
	}
}

func (m *model) listHeight() int {
	h := m.termHeight - 1 // Subtract 1 for location bar.
	if m.showStatusBar() {
		h--
	}
	return h
}

func (m *model) showStatusBar() bool {
	if len(m.toBeDeleted) > 0 {
		return true
	}
	if m.yankedFileDisplay != "" {
		return true
	}
	if m.pastedFilePath != "" {
		return true
	}
	if m.pasteError != "" {
		return true
	}
	if m.statusBar != nil {
		return true
	}
	return false
}

func (m *model) updateOffset() {
	height := m.listHeight()
	// Scrolling down.
	if m.r >= m.offset+height {
		m.offset = m.r - height + 1
	}
	// Scrolling up.
	if m.r < m.offset {
		m.offset = m.r
	}
	// Don't scroll more than there are rows.
	if m.offset > m.rows-height && m.rows > height {
		m.offset = m.rows - height
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m *model) saveCursorPosition() {
	m.positions[m.path] = position{
		c:      m.c,
		r:      m.r,
		offset: m.offset,
	}
}

func (m *model) currentFile() (fs.DirEntry, bool) {
	i := m.c*m.rows + m.r
	if i >= len(m.files) || i < 0 {
		return nil, false
	}
	return m.files[i], true
}

func (m *model) currentFileName() (string, bool) {
	f, ok := m.currentFile()
	if !ok {
		return "", false
	}
	return f.Name(), true
}

func (m *model) filePath() (string, bool) {
	fileName, ok := m.currentFileName()
	if !ok {
		return fileName, false
	}
	return path.Join(m.path, fileName), true
}

func (m *model) pasteFile(srcPath, destPath string) error {
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return err
	}

	if srcInfo.IsDir() {
		if isSubPath(srcPath, destPath) {
			return fmt.Errorf("cannot paste a directory into itself")
		}
		return copyDir(srcPath, destPath)
	}
	return copyFile(srcPath, destPath)
}

func (m *model) open() tea.Cmd {
	filePath, ok := m.filePath()
	if !ok {
		return nil
	}

	var commandString string
	if commandString, ok = openWith[extension(filePath)]; ok {
	} else {
		commandString = lookup([]string{"WALK_EDITOR", "EDITOR"}, "less")
	}

	commandSlice := append(Split(commandString, " "), filePath)
	execCmd := exec.Command(commandSlice[0], commandSlice[1:]...)
	return tea.ExecProcess(execCmd, func(err error) tea.Msg {
		// Note: we could return a message here indicating that editing is
		// finished and altering our application about any errors. For now,
		// however, that's not necessary.
		return nil
	})
}

func (m *model) preview() {
	if !m.previewMode {
		return
	}
	filePath, ok := m.filePath()
	if !ok {
		// Normally this should not happen
		m.previewContent = warning.Render("Invalid file to preview")
		return
	}

	fileInfo, err := os.Stat(filePath)
	if err != nil {
		m.previewContent = warning.Render(err.Error())
		return
	}

	width := m.termWidth / 2
	height := m.termHeight - 1 // Subtract 1 for name bar.

	if fileInfo.IsDir() {
		files, err := os.ReadDir(filePath)
		if err != nil {
			m.previewContent = warning.Render(err.Error())
			return
		}

		if len(files) == 0 {
			m.previewContent = warning.Render("No files")
			return
		}

		names, rows, columns := wrap(files, width, height, nil)

		output := make([]string, rows)
		for j := 0; j < rows; j++ {
			row := make([]string, columns)
			for i := 0; i < columns; i++ {
				row[i] = names[i][j]
			}
			output[j] = Join(row, separator)
		}
		if len(output) >= height {
			output = output[0:height]
		}
		m.previewContent = Join(output, "\n")
		return
	}

	if isImage(filePath) {
		img, err := drawImage(filePath, width, height)
		if err != nil {
			m.previewContent = warning.Render("No image preview available")
			return
		}
		m.previewContent = img
		return
	}

	var content []byte
	// If file is too big (> 100kb), read only first 100kb.
	if fileInfo.Size() > 100*1024 {
		file, err := os.Open(filePath)
		if err != nil {
			m.previewContent = err.Error()
			return
		}
		defer file.Close()
		content = make([]byte, 100*1024)
		_, err = file.Read(content)
		if err != nil {
			m.previewContent = err.Error()
			return
		}
	} else {
		content, err = os.ReadFile(filePath)
		if err != nil {
			m.previewContent = err.Error()
			return
		}
	}

	switch {
	case utf8.Valid(content):
		previewContent := leaveOnlyPrintable(content)
		m.previewContent = previewContent

		if withHighlight {
			var buf bytes.Buffer
			lexer := lexers.Match(filePath)
			if lexer == nil {
				lexer = lexers.Fallback
			}
			if err := quick.Highlight(&buf, previewContent, lexer.Config().Name, "terminal256", "friendly"); err == nil {
				m.previewContent = buf.String()
			}
		}
	default:
		m.previewContent = warning.Render("No preview available")
	}
}

// TODO: Write tests for this function.
func wrap(files []os.DirEntry, width int, height int, callback func(name string, i, j int)) ([][]string, int, int) {
	// If the directory is empty, return no names, rows and columns.
	if len(files) == 0 {
		return nil, 0, 0
	}

	// If it's possible to fit all files in one column on a third of the screen,
	// just use one column. Otherwise, let's squeeze listing in half of screen.
	columns := len(files) / max(1, height/3)
	if columns <= 0 {
		columns = 1
	}

	// Max number of files to display in one column is 10 or 4 columns in total.
	columnsEstimate := int(math.Ceil(float64(len(files)) / 10))
	columns = max(columns, min(columnsEstimate, 4))

	// For large lists, don't use more than 2 columns.
	if len(files) > 100 {
		columns = 2
	}

	// Fifteenth column is enough for everyone.
	if columns > 15 {
		columns = 15
	}

start:
	// Let's try to fit everything in terminal width with this many columns.
	// If we are not able to do it, decrease column number and goto start.
	rows := int(math.Ceil(float64(len(files)) / float64(columns)))
	names := make([][]string, columns)
	n := 0

	for i := 0; i < columns; i++ {
		names[i] = make([]string, rows)
		maxNameSize := 0 // We will use this to determine max name size, and pad names in column with spaces.
		for j := 0; j < rows; j++ {
			if n >= len(files) {
				break // No more files to display.
			}
			name := ""
			if showIcons {
				info, err := files[n].Info()
				if err == nil {
					icon := icons.getIcon(info)
					if icon != "" {
						name += icon + " "
					}
				}
			}
			name += files[n].Name()
			if callback != nil {
				callback(files[n].Name(), i, j)
			}
			if files[n].IsDir() {
				// Dirs should have a slash at the end.
				name += fileSeparator
			}

			n++ // Next file.

			if maxNameSize < strlen(name) {
				maxNameSize = strlen(name)
			}
			names[i][j] = name
		}

		// Append spaces to make all names in one column of same size.
		for j := 0; j < rows; j++ {
			names[i][j] += Repeat(" ", max(maxNameSize-strlen(names[i][j]), 0))
		}
	}

	// Let's verify was all columns have at least one file.
	for i := 0; i < columns; i++ {
		if names[i] == nil {
			columns--
			goto start
		}
		columnHaveAtLeastOneFile := false
		for j := 0; j < rows; j++ {
			if names[i][j] != "" {
				columnHaveAtLeastOneFile = true
				break
			}
		}
		if !columnHaveAtLeastOneFile {
			columns--
			goto start
		}
	}

	for j := 0; j < rows; j++ {
		row := make([]string, columns)
		for i := 0; i < columns; i++ {
			row[i] = names[i][j]
		}
		if strlen(Join(row, separator)) > width && columns > 1 {
			// Yep. No luck, let's decrease number of columns and try one more time.
			columns--
			goto start
		}
	}
	return names, rows, columns
}

func (m *model) dontDoPendingDeletions() {
	msg := "\n"
	if len(m.toBeDeleted) == 1 {
		msg += "\nSelected file was not deleted"
	} else if len(m.toBeDeleted) > 1 {
		msg += "\nSelected files were not deleted"
	}

	fmt.Fprintf(os.Stderr, msg)
}

func (m *model) performPendingDeletions() {
	for _, toDelete := range m.toBeDeleted {
		remove(toDelete.path)
	}
	m.toBeDeleted = nil
}

func sanitize(s string) string {
	// Trim trailing whitespaces
	s = TrimSpace(s)

	// Trim the trailing forward slash if it's a directory
	// Will this be different in different OSes? Maybe not because of the runtime.GOOS == "windows" conditional in View()
	// function
	s = TrimSuffix(s, "/")

	// If --icons args is passed, trim those too
	if showIcons && len(s) > 4 {
		s = s[4:]
	}

	return s
}

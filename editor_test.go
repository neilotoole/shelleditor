package shelleditor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// echoArgsEnv, when set, makes the test binary act as an editor that
// writes its args, one per line, to the file named by echoArgsEnv.
const echoArgsEnv = "SHELLEDITOR_TEST_ECHO_ARGS_TO"

func TestMain(m *testing.M) {
	if out := os.Getenv(echoArgsEnv); out != "" {
		if err := os.WriteFile(out, []byte(strings.Join(os.Args[1:], "\n")), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRunning_FalseWhenNoEditorRuns(t *testing.T) {
	if Running() {
		t.Fatal("Running: got true, want false with no editor running")
	}
	ed := Editor{Args: []string{os.Args[0]}}
	t.Setenv(echoArgsEnv, filepath.Join(t.TempDir(), "args"))
	if err := ed.Launch("file.txt"); err != nil {
		t.Fatal(err)
	}
	if Running() {
		t.Fatal("Running: got true after Launch returned, want false")
	}
}

func TestNewDefaultEditor_SplitsOnRunsOfWhitespace(t *testing.T) {
	t.Setenv("EDITOR", "code  --wait")

	ed := NewDefaultEditor("EDITOR")

	want := []string{"code", "--wait"}
	if !reflect.DeepEqual(ed.Args, want) {
		t.Fatalf("Args: got %q, want %q", ed.Args, want)
	}
	if ed.Shell {
		t.Fatalf("Shell: got true, want false")
	}
}

func TestNewDefaultEditor_WhitespaceOnlyFallsBackToDefault(t *testing.T) {
	t.Setenv("EDITOR", "   ")

	ed := NewDefaultEditor("EDITOR")

	want := []string{platformize(defaultEditor, windowsEditor)}
	if !reflect.DeepEqual(ed.Args, want) {
		t.Fatalf("Args: got %q, want %q", ed.Args, want)
	}
}

func TestArgs_CmdShellQuotesPathVerbatim(t *testing.T) {
	ed := Editor{Args: []string{"cmd", "/C", `notepad`}, Shell: true}

	got := ed.args(`C:\Users\some one\file.txt`)

	want := []string{"cmd", "/C", `notepad "C:\Users\some one\file.txt"`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLaunch_EditorNotFoundWrapsErrNotFound(t *testing.T) {
	ed := Editor{Args: []string{"shelleditor-no-such-editor-xyz"}}

	err := ed.Launch("file.txt")

	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("got err %v, want one wrapping exec.ErrNotFound", err)
	}
}

func TestNewDefaultEditor_ShellIgnoresSHELL(t *testing.T) {
	t.Setenv("SHELL", "/usr/bin/pwsh")
	t.Setenv("EDITOR", `"my editor" --wait`)

	ed := NewDefaultEditor("EDITOR")

	want := []string{"/bin/sh", "-c", `"my editor" --wait`}
	if runtime.GOOS == "windows" {
		want = []string{"cmd", "/C", `"my editor" --wait`}
	}
	if !reflect.DeepEqual(ed.Args, want) || !ed.Shell {
		t.Fatalf("got Args %q, Shell %v; want %q, true", ed.Args, ed.Shell, want)
	}
}

// TestLaunch_ShellRunsQuotedEditorOnPathWithSpaces runs a real editor (a
// copy of the test binary) via the shell, with spaces in the paths of both
// the editor and the file.
func TestLaunch_ShellRunsQuotedEditorOnPathWithSpaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a b")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "echo args")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	copyExecutable(t, exe)
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	t.Setenv(echoArgsEnv, argsFile)
	t.Setenv("EDITOR", `"`+exe+`" --wait`)
	path := filepath.Join(dir, "it's here.txt")

	ed := NewDefaultEditor("EDITOR")
	if !ed.Shell {
		t.Fatalf("got Shell false, want true for EDITOR with quotes")
	}
	if err := ed.Launch(path); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("editor did not run: %v", err)
	}
	if want := "--wait\n" + path; string(got) != want {
		t.Fatalf("editor got args %q, want %q", got, want)
	}
}

// copyExecutable copies the test binary to dst.
func copyExecutable(t *testing.T, dst string) {
	t.Helper()
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
}

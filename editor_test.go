package shelleditor

import (
	"errors"
	"os/exec"
	"reflect"
	"testing"
)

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

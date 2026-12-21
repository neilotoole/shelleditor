/*
Copyright 2015 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package shelleditor

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// sorry, blame Git
	// TODO: on Windows rely on 'start' to launch the editor associated
	// with the given file type. If we can't because of the need of
	// blocking, use a script with 'ftype' and 'assoc' to detect it.
	defaultEditor = "vi"
	defaultShell  = "/bin/sh"
	windowsEditor = "notepad"
	windowsShell  = "cmd"
)

// Editor holds the command-line args to fire up the editor.
type Editor struct {
	Args  []string
	Shell bool
}

// NewDefaultEditor creates a struct Editor that uses the OS environment to
// locate the editor program, looking at EDITOR environment variable to find
// the proper command line. If the provided editor has no spaces, or no quotes,
// it is treated as a bare command to be loaded. Otherwise, the string will
// be passed to the shell for execution: /bin/sh, or cmd on Windows.
func NewDefaultEditor(envs ...string) Editor {
	if len(envs) == 0 {
		envs = []string{"EDITOR"}
	}
	args, shell := defaultEnvEditor(envs)
	return Editor{
		Args:  args,
		Shell: shell,
	}
}

// defaultEnvShell returns the shell command that runs an EDITOR value
// that needs shell parsing. Like git, it uses /bin/sh rather than $SHELL:
// EDITOR values are written for sh, and the path is quoted for sh. On
// Windows, $SHELL is often a Unix path (such as from Git Bash) that cannot
// be run, so cmd is used.
func defaultEnvShell() []string {
	if runtime.GOOS == "windows" {
		return []string{windowsShell, "/C"}
	}
	return []string{defaultShell, "-c"}
}

func defaultEnvEditor(envs []string) ([]string, bool) {
	var editor string
	for _, env := range envs {
		if env == "" {
			continue
		}
		if editor = strings.TrimSpace(os.Getenv(env)); editor != "" {
			break
		}
	}
	if editor == "" {
		editor = platformize(defaultEditor, windowsEditor)
	}
	fields := strings.Fields(editor)
	if len(fields) == 1 {
		return fields, false
	}
	if !strings.ContainsAny(editor, "\"'\\") {
		return fields, false
	}
	// rather than parse the shell arguments ourselves, punt to the shell
	shell := defaultEnvShell()
	return append(shell, editor), true
}

func (e Editor) args(path string) []string {
	args := make([]string, len(e.Args))
	copy(args, e.Args)
	if e.Shell {
		args[len(args)-1] += " " + shellQuote(path, isCmdShell(args))
	} else {
		args = append(args, path)
	}
	return args
}

// isCmdShell reports whether args run a command via cmd.exe. The shell flag
// precedes the command string: "/C" for cmd.exe, "-c" for POSIX shells.
func isCmdShell(args []string) bool {
	return len(args) >= 2 && strings.EqualFold(args[len(args)-2], "/C")
}

// shellQuote quotes path so that the shell passes it to the editor as a
// single literal argument. For cmd.exe, which has no escape mechanism
// inside double quotes, the path is double-quoted (Windows paths cannot
// contain a double quote). cmd.exe still expands %VAR% in the path. For
// POSIX shells, the path is single-quoted,
// and each single quote in it is replaced by:
//
//	'\''
func shellQuote(path string, isCmd bool) string {
	if isCmd {
		return `"` + path + `"`
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// Launch opens the file at path in the editor, and returns when the editor
// exits. The terminal state is saved before the editor starts and restored
// after it exits.
//
// While the editor runs, Launch traps SIGINT and SIGQUIT and does not act
// on them, as git does: when they come from the terminal, the editor
// receives them too, and decides what to do. A SIGINT or SIGQUIT sent only
// to this process does not stop the editor. SIGTERM and SIGHUP are
// forwarded to the editor, and Launch returns an error reporting the
// signal, even if the editor exits successfully. Either way, Launch
// returns once the editor exits, so the caller's cleanup runs. Signals
// that were ignored when the program started are not trapped.
//
// If the editor fails, the returned error wraps the underlying error, such
// as exec.ErrNotFound or an *exec.ExitError.
func (e Editor) Launch(path string) error {
	if len(e.Args) == 0 {
		return fmt.Errorf("no editor defined, can't open %s", path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	args := e.args(abs)
	cmd := exec.Command(args[0], args[1:]...)
	if e.Shell {
		setShellCmdLine(cmd, args)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := runEditor(cmd); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("unable to launch the editor %q: %w", strings.Join(e.Args, " "), err)
		}
		return fmt.Errorf("there was a problem with the editor %q: %w", strings.Join(e.Args, " "), err)
	}
	return nil
}

// LaunchTempFile copies r into a new temporary file, named with the given
// prefix and suffix, in the default directory for temporary files. It then
// invokes Launch with the path of that file. It returns the contents of the
// file after the editor exits, the path of the temporary file so the caller
// can remove it, and any error. If the temporary file cannot be written,
// LaunchTempFile removes it and returns an empty path.
func (e Editor) LaunchTempFile(prefix, suffix string, r io.Reader) ([]byte, string, error) {
	f, err := os.CreateTemp("", prefix+"*"+suffix)
	if err != nil {
		return nil, "", err
	}
	path := f.Name()
	_, err = io.Copy(f, r)
	// Close the file before Launch, so the editor can claim it. A close
	// error can mean the content was not written.
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return nil, "", err
	}
	if err := e.Launch(path); err != nil {
		return nil, path, err
	}
	bytes, err := os.ReadFile(path)
	return bytes, path, err
}

func platformize(linux, windows string) string {
	if runtime.GOOS == "windows" {
		return windows
	}
	return linux
}

// SetLogger sets the logger to use.
//
// Deprecated: shelleditor does not log anything, so SetLogger has no
// effect. It will be removed in a future release.
func SetLogger(*slog.Logger) {}

//go:build !windows

package shelleditor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestArgs_PosixShellPassesPathLiterally(t *testing.T) {
	// The path contains characters that the shell would expand or
	// interpret if the path were not quoted correctly.
	path := "/tmp/a b/$HOME/`echo pwned`/it's \"quoted\"\\.txt"
	ed := Editor{Args: []string{"sh", "-c", "printf %s"}, Shell: true}

	args := ed.args(path)
	out, err := exec.Command(args[0], args[1:]...).Output()
	if err != nil {
		t.Fatalf("run %q: %v", args, err)
	}

	if string(out) != path {
		t.Fatalf("shell saw path %q, want %q", out, path)
	}
}

func TestLaunch_EditorExitStatusIsWrapped(t *testing.T) {
	// The path is appended as an extra arg, which sh -c assigns to $0.
	ed := Editor{Args: []string{"sh", "-c", "exit 3"}}

	err := ed.Launch("file.txt")

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("got err %v, want one wrapping *exec.ExitError", err)
	}
	if exitErr.ExitCode() != 3 {
		t.Fatalf("exit code: got %d, want 3", exitErr.ExitCode())
	}
}

func TestLaunchTempFile_ReturnsEditedContent(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	ed := Editor{Args: []string{"sh", "-c", `printf edited > "$0"`}}

	got, path, err := ed.LaunchTempFile("shelleditor-test", ".txt", strings.NewReader("original"))
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != "edited" {
		t.Fatalf("content: got %q, want %q", got, "edited")
	}
	if path == "" {
		t.Fatalf("path: got empty, want temp file path")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestLaunchTempFile_WriteFailureRemovesFileAndReturnsNoPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	ed := Editor{Args: []string{"true"}}

	_, path, err := ed.LaunchTempFile("shelleditor-test", ".txt", errReader{})

	if err == nil {
		t.Fatal("got nil err, want read error")
	}
	if path != "" {
		t.Fatalf("path: got %q, want empty because the file was removed", path)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("temp dir not empty: %v", entries)
	}
}

// The signal tests run the scenario in a child copy of the test binary,
// because the old behavior was to terminate the process, which would
// otherwise take the whole test run down with it.

const helperEnv = "SHELLEDITOR_SIGNAL_HELPER"

func TestLaunch_SIGTERMIsForwardedToEditorAndLaunchReturns(t *testing.T) {
	out := runSignalHelper(t, "TestLaunch_SIGTERMIsForwardedToEditorAndLaunchReturns", func() error {
		err := launchAndSignal(syscall.SIGTERM, "exec sleep 30")

		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return fmt.Errorf("got err %v, want *exec.ExitError", err)
		}
		ws, ok := exitErr.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
			return fmt.Errorf("editor did not die from SIGTERM: %v", err)
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestLaunch_SIGTERMIsReportedWhenEditorExitsZero(t *testing.T) {
	out := runSignalHelper(t, "TestLaunch_SIGTERMIsReportedWhenEditorExitsZero", func() error {
		// The editor handles SIGTERM by exiting 0. Launch must still
		// report the signal, so the caller does not use the content.
		err := launchAndSignal(syscall.SIGTERM, "trap 'exit 0' TERM; while :; do sleep 0.1; done")
		if err == nil {
			return errors.New("got nil err, want one reporting SIGTERM")
		}
		if !strings.Contains(err.Error(), syscall.SIGTERM.String()) {
			return fmt.Errorf("err does not mention the signal: %v", err)
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestLaunch_SIGINTDoesNotAbortLaunch(t *testing.T) {
	out := runSignalHelper(t, "TestLaunch_SIGINTDoesNotAbortLaunch", func() error {
		// SIGINT goes only to this process, not the editor, so the editor
		// runs to completion and Launch reports success.
		return launchAndSignal(syscall.SIGINT, "sleep 1")
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestRunning_TrueWhenCallerGetsSIGINT(t *testing.T) {
	out := runSignalHelper(t, "TestRunning_TrueWhenCallerGetsSIGINT", func() error {
		if Running() {
			return errors.New("Running is true before Launch")
		}
		// The program's own handler, as in a program that cancels its
		// work on Ctrl-C. Go delivers SIGINT to it as well as to Launch.
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt)
		defer signal.Stop(sigCh)
		runningAtSignal := make(chan bool, 1)
		go func() {
			<-sigCh
			runningAtSignal <- Running()
		}()

		if err := launchAndSignal(syscall.SIGINT, "sleep 1"); err != nil {
			return fmt.Errorf("Launch: %w", err)
		}
		select {
		case r := <-runningAtSignal:
			if !r {
				return errors.New("Running is false when the program's handler gets SIGINT")
			}
		case <-time.After(5 * time.Second):
			return errors.New("the program's handler didn't get SIGINT")
		}
		if Running() {
			return errors.New("Running is true after Launch returns")
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

// launchAndSignal launches an editor that runs script, waits until the
// editor has started, then sends sig to the current process.
func launchAndSignal(sig syscall.Signal, script string) error {
	dir, err := os.MkdirTemp("", "shelleditor-sig")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "file.txt")
	started := path + ".started"

	ed := Editor{Args: []string{"sh", "-c", `touch "$0.started"; ` + script}}

	go func() {
		for {
			if _, err := os.Stat(started); err == nil {
				_ = syscall.Kill(os.Getpid(), sig)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	return ed.Launch(path)
}

// runSignalHelper runs fn in a child process (re-executing the named
// test), and returns a description of any failure, or empty on success.
func runSignalHelper(t *testing.T, testName string, fn func() error) string {
	t.Helper()
	if os.Getenv(helperEnv) == testName {
		if err := fn(); err != nil {
			fmt.Fprintln(os.Stderr, "HELPER FAILED:", err)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "HELPER OK")
		os.Exit(0)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(), helperEnv+"="+testName)
	cmd.Stdin = nil
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.Stdout = io.Discard
	// If the helper dies, an orphaned editor may hold stderr open.
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()

	if ctx.Err() != nil {
		return "helper timed out: Launch did not return after the signal"
	}
	if err != nil || !strings.Contains(stderr.String(), "HELPER OK") {
		return fmt.Sprintf("helper failed (%v): %s", err, stderr.String())
	}
	return ""
}

func TestIsEditorSignal_CtrlCThatQuitsTheEditor(t *testing.T) {
	out := runSignalHelper(t, "TestIsEditorSignal_CtrlCThatQuitsTheEditor", func() error {
		// The program's own handler, which gets to the signal late: after
		// the Ctrl-C has quit the editor and Launch has returned. By then
		// Running is false, so it can't tell the Ctrl-C was the editor's.
		sigCh := make(chan os.Signal, 4)
		signal.Notify(sigCh, os.Interrupt)
		defer signal.Stop(sigCh)

		// A Ctrl-C from the terminal goes to the whole foreground process
		// group: this process and the editor, which quits on it.
		_ = launchAndCtrlC("exec sleep 30")
		if Running() {
			return errors.New("Running is true after Launch returns")
		}
		if err := recvSIGINT(sigCh, true); err != nil {
			return fmt.Errorf("the Ctrl-C that quit the editor: %w", err)
		}

		// A Ctrl-C after the editor has exited is the program's.
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := recvSIGINT(sigCh, false); err != nil {
			return fmt.Errorf("a Ctrl-C after the editor exited: %w", err)
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestIsEditorSignal_CtrlCWhileTheEditorRuns(t *testing.T) {
	out := runSignalHelper(t, "TestIsEditorSignal_CtrlCWhileTheEditorRuns", func() error {
		// The handler gets to the signal while the editor still runs.
		sigCh := make(chan os.Signal, 4)
		signal.Notify(sigCh, os.Interrupt)
		defer signal.Stop(sigCh)
		inEditor := make(chan error, 1)
		go func() { inEditor <- recvSIGINT(sigCh, true) }()

		if err := launchAndSignal(syscall.SIGINT, "sleep 1"); err != nil {
			return fmt.Errorf("Launch: %w", err)
		}
		if err := <-inEditor; err != nil {
			return fmt.Errorf("a Ctrl-C while the editor runs: %w", err)
		}

		// That signal was the editor's, and is accounted for: the next
		// one, after the editor has exited, is the program's.
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := recvSIGINT(sigCh, false); err != nil {
			return fmt.Errorf("a Ctrl-C after the editor exited: %w", err)
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

// recvSIGINT receives a signal from sigCh, and checks that IsEditorSignal
// reports it as the editor's, or not, as want says.
func recvSIGINT(sigCh <-chan os.Signal, want bool) error {
	select {
	case sig := <-sigCh:
		if got := IsEditorSignal(sig); got != want {
			return fmt.Errorf("IsEditorSignal(%v): got %v, want %v", sig, got, want)
		}
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("the handler didn't get SIGINT")
	}
}

// launchAndCtrlC launches an editor that runs script, waits until it has
// started, then sends SIGINT to this process and to the editor, as a
// Ctrl-C in the terminal does. It returns Launch's error.
func launchAndCtrlC(script string) error {
	dir, err := os.MkdirTemp("", "shelleditor-sig")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "file.txt")
	pidFile := path + ".pid"

	// The editor writes its pid with the shell's own echo, then runs
	// script; exec keeps the pid. No external command runs in between: a
	// shell waiting for one ignores a SIGINT that the command survives, so
	// the editor wouldn't quit.
	ed := Editor{Args: []string{"sh", "-c", `echo $$ > "$0.pid"; ` + script}}

	go func() {
		for {
			// echo writes the pid and newline in one write, so a line
			// ending in a newline is the whole pid.
			if b, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(b), "\n") {
				var pid int
				if _, err = fmt.Sscan(string(b), &pid); err == nil && pid > 0 {
					_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
					_ = syscall.Kill(pid, syscall.SIGINT)
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	return ed.Launch(path)
}

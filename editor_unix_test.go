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

func TestNotify_CtrlCThatQuitsTheEditor(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_CtrlCThatQuitsTheEditor", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt)
		defer Stop(c)

		// A Ctrl-C from the terminal goes to the whole foreground process
		// group: this process and the editor, which quits on it.
		err := launchAndCtrlC("exec sleep 30")
		if err := wantKilledBy(err, syscall.SIGINT); err != nil {
			return err
		}
		if Running() {
			return errors.New("Running is true after Launch returns")
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("the Ctrl-C that quit the editor: %w", err)
		}

		// A Ctrl-C after the editor has exited is the program's, once.
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := wantSignal(c, syscall.SIGINT); err != nil {
			return err
		}
		return wantNoSignal(c)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_CtrlCWhileTheEditorRuns(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_CtrlCWhileTheEditorRuns", func() error {
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt)
		defer Stop(c)

		// SIGINT to this process only: the editor runs on and exits 0.
		if err := launchAndSignal(syscall.SIGINT, "sleep 1"); err != nil {
			return fmt.Errorf("Launch: %w", err)
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("a Ctrl-C while the editor ran: %w", err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		return wantSignal(c, syscall.SIGINT)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_ConcurrentLaunches(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_ConcurrentLaunches", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt)
		defer Stop(c)

		// Two editors at once, each running until its release file
		// appears.
		dir, err := os.MkdirTemp("", "shelleditor-sig")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		errs := make([]chan error, 2)
		for i := range errs {
			errs[i] = make(chan error, 1)
			path := filepath.Join(dir, fmt.Sprintf("file%d.txt", i))
			ed := Editor{Args: []string{"sh", "-c",
				`touch "$0.started"; while [ ! -e "$0.release" ]; do sleep 0.05; done`}}
			go func(errCh chan error) { errCh <- ed.Launch(path) }(errs[i])
		}
		started := func(i int) string { return filepath.Join(dir, fmt.Sprintf("file%d.txt.started", i)) }
		release := func(i int) error {
			return os.WriteFile(filepath.Join(dir, fmt.Sprintf("file%d.txt.release", i)), nil, 0o600)
		}
		if err := waitForFiles(started(0), started(1)); err != nil {
			return err
		}

		// A Ctrl-C while both run, then one while only the second runs.
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := release(0); err != nil {
			return err
		}
		if err := <-errs[0]; err != nil {
			return fmt.Errorf("first Launch: %w", err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := release(1); err != nil {
			return err
		}
		if err := <-errs[1]; err != nil {
			return fmt.Errorf("second Launch: %w", err)
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("Ctrl-Cs while editors ran: %w", err)
		}

		// The next Ctrl-C is the program's, once.
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := wantSignal(c, syscall.SIGINT); err != nil {
			return err
		}
		return wantNoSignal(c)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_BackToBackLaunches(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_BackToBackLaunches", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt)
		defer Stop(c)

		// A Ctrl-C quits the first editor, and a second runs at once.
		if err := wantKilledBy(launchAndCtrlC("exec sleep 30"), syscall.SIGINT); err != nil {
			return err
		}
		ed := Editor{Args: []string{"true"}}
		if err := ed.Launch(filepath.Join(os.TempDir(), "shelleditor-unused.txt")); err != nil {
			return fmt.Errorf("second Launch: %w", err)
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("the Ctrl-C that quit the first editor: %w", err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		return wantSignal(c, syscall.SIGINT)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_CtrlCBeforeTheEditorIsRelayed(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_CtrlCBeforeTheEditorIsRelayed", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt)
		defer Stop(c)

		// The Ctrl-C arrives just before Launch: it's the program's, even
		// though the relay may get to it only once the editor runs. kill
		// can return before the runtime has the signal, so wait until it
		// does, as it would for a Ctrl-C pressed any earlier.
		seen := make(chan os.Signal, 1)
		signal.Notify(seen, os.Interrupt)
		defer signal.Stop(seen)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := wantSignal(seen, syscall.SIGINT); err != nil {
			return err
		}
		// The editor outlasts the slow relay's delay, so that only the
		// flush before the editor starts can relay the signal in time.
		ed := Editor{Args: []string{"sh", "-c", "sleep 1"}}
		if err := ed.Launch(filepath.Join(os.TempDir(), "shelleditor-unused.txt")); err != nil {
			return fmt.Errorf("Launch: %w", err)
		}
		return wantSignal(c, syscall.SIGINT)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_SIGTERMIsRelayedWhileTheEditorRuns(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_SIGTERMIsRelayedWhileTheEditorRuns", func() error {
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt, syscall.SIGTERM)
		defer Stop(c)

		// Launch forwards SIGTERM to the editor, and the program gets it too.
		if err := wantKilledBy(launchAndSignal(syscall.SIGTERM, "exec sleep 30"), syscall.SIGTERM); err != nil {
			return err
		}
		return wantSignal(c, syscall.SIGTERM)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_FailedLaunch(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_FailedLaunch", func() error {
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt)
		defer Stop(c)

		ed := Editor{Args: []string{"shelleditor-no-such-editor"}}
		if err := ed.Launch(filepath.Join(os.TempDir(), "shelleditor-unused.txt")); !errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("Launch: got %v, want exec.ErrNotFound", err)
		}
		if Running() {
			return errors.New("Running is true after a failed Launch")
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		return wantSignal(c, syscall.SIGINT)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_SIGQUITWhileTheEditorRuns(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_SIGQUITWhileTheEditorRuns", func() error {
		c := make(chan os.Signal, 4)
		Notify(c, syscall.SIGQUIT)
		defer Stop(c)

		if err := launchAndSignal(syscall.SIGQUIT, "sleep 1"); err != nil {
			return fmt.Errorf("Launch: %w", err)
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("a Ctrl-\\ while the editor ran: %w", err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGQUIT)
		return wantSignal(c, syscall.SIGQUIT)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_AllSignals(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_AllSignals", func() error {
		slowRelay()
		// Room for the signals the test skips, such as the runtime's own
		// SIGURG, so that a SIGINT relayed by mistake isn't dropped.
		c := make(chan os.Signal, 64)
		Notify(c)
		defer Stop(c)

		// With every signal relayed, the editor's Ctrl-C is still dropped.
		if err := wantKilledBy(launchAndCtrlC("exec sleep 30"), syscall.SIGINT); err != nil {
			return err
		}
		if err := wantNoSignalExcept(c, syscall.SIGCHLD, syscall.SIGURG, syscall.SIGWINCH); err != nil {
			return fmt.Errorf("the Ctrl-C that quit the editor: %w", err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
		return wantSignalExcept(c, syscall.SIGUSR1, syscall.SIGCHLD, syscall.SIGURG, syscall.SIGWINCH)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_AgainAddsSignalsOnce(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_AgainAddsSignalsOnce", func() error {
		c := make(chan os.Signal, 4)
		Notify(c, syscall.SIGUSR1, nil)
		Notify(c, syscall.SIGUSR1, syscall.SIGUSR2)
		defer Stop(c)

		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
		if err := wantSignal(c, syscall.SIGUSR1); err != nil {
			return err
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("SIGUSR1, notified twice: %w", err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR2)
		return wantSignal(c, syscall.SIGUSR2)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_NilSignalDoesntSkipTheFlush(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_NilSignalDoesntSkipTheFlush", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, nil, os.Interrupt)
		defer Stop(c)

		if err := wantKilledBy(launchAndCtrlC("exec sleep 30"), syscall.SIGINT); err != nil {
			return err
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("the Ctrl-C that quit the editor: %w", err)
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_CtrlBackslashThatQuitsTheEditor(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_CtrlBackslashThatQuitsTheEditor", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, syscall.SIGQUIT)
		defer Stop(c)

		// Only SIGQUIT is subscribed, so it's what the barrier uses.
		if err := wantKilledBy(launchAndInterrupt(syscall.SIGQUIT, "exec sleep 30"), syscall.SIGQUIT); err != nil {
			return err
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("the Ctrl-\\ that quit the editor: %w", err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGQUIT)
		return wantSignal(c, syscall.SIGQUIT)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_SIGINTIgnored(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_SIGINTIgnored", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt, syscall.SIGQUIT)
		defer Stop(c)
		// With SIGINT ignored, the barrier uses SIGQUIT.
		signal.Ignore(os.Interrupt)

		if err := wantKilledBy(launchAndInterrupt(syscall.SIGQUIT, "exec sleep 30"), syscall.SIGQUIT); err != nil {
			return err
		}
		if err := wantNoSignal(c); err != nil {
			return fmt.Errorf("the Ctrl-\\ that quit the editor: %w", err)
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestNotify_AgainAfterReset(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_AgainAfterReset", func() error {
		c := make(chan os.Signal, 4)
		Notify(c, syscall.SIGUSR1)
		defer Stop(c)
		// signal.Reset stops the relay too; Notify again starts it again.
		// If it didn't, SIGUSR1's default action would end this process.
		signal.Reset(syscall.SIGUSR1)
		Notify(c, syscall.SIGUSR1)

		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
		return wantSignal(c, syscall.SIGUSR1)
	})
	if out != "" {
		t.Fatal(out)
	}
}

// sliceSignal is an os.Signal whose type can't be compared or used as a
// map key. os/signal ignores it.
type sliceSignal []int

func (sliceSignal) String() string { return "slice signal" }
func (sliceSignal) Signal()        {}

func TestNotify_UnsupportedSignalIsIgnored(t *testing.T) {
	out := runSignalHelper(t, "TestNotify_UnsupportedSignalIsIgnored", func() error {
		c := make(chan os.Signal, 4)
		Notify(c, sliceSignal{1}, syscall.SIGUSR1)
		defer Stop(c)

		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
		return wantSignal(c, syscall.SIGUSR1)
	})
	if out != "" {
		t.Fatal(out)
	}
}

func TestStop_RelaysASignalAlreadyReceived(t *testing.T) {
	out := runSignalHelper(t, "TestStop_RelaysASignalAlreadyReceived", func() error {
		slowRelay()
		c := make(chan os.Signal, 4)
		Notify(c, os.Interrupt)

		// Wait until the runtime has the signal, and the relay is busy
		// with it, then Stop: like signal.Stop, Stop relays it before it
		// returns, and nothing reaches c after that.
		seen := make(chan os.Signal, 1)
		signal.Notify(seen, os.Interrupt)
		defer signal.Stop(seen)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		if err := wantSignal(seen, syscall.SIGINT); err != nil {
			return err
		}
		time.Sleep(50 * time.Millisecond)
		Stop(c)
		select {
		case got := <-c:
			if got != syscall.SIGINT {
				return fmt.Errorf("got %v, want %v", got, syscall.SIGINT)
			}
		default:
			return errors.New("Stop returned before relaying the signal it had")
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		return wantNoSignal(c)
	})
	if out != "" {
		t.Fatal(out)
	}
}

// TestStop_RestoresDefault checks that Stop, like signal.Stop, returns a
// signal to its default behavior once no channel wants it, even while
// another channel is notified of other signals: here SIGTERM kills the
// child process.
func TestStop_RestoresDefault(t *testing.T) {
	const name = "TestStop_RestoresDefault"
	if os.Getenv(helperEnv) == name {
		keep, tmp := make(chan os.Signal, 1), make(chan os.Signal, 1)
		Notify(keep, os.Interrupt)
		Notify(tmp, syscall.SIGTERM)
		Stop(tmp)
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(2 * time.Second)
		fmt.Fprintln(os.Stderr, "still alive after SIGTERM")
		os.Exit(0)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+name+"$")
	cmd.Env = append(os.Environ(), helperEnv+"="+name)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err := wantKilledBy(err, syscall.SIGTERM); err != nil {
		t.Fatalf("child: %v: %s", err, stderr.String())
	}
}

func TestStop(t *testing.T) {
	out := runSignalHelper(t, "TestStop", func() error {
		c1, c2 := make(chan os.Signal, 4), make(chan os.Signal, 4)
		Notify(c1, syscall.SIGUSR1)
		Notify(c2, syscall.SIGUSR1)
		defer Stop(c2)
		Stop(c1)

		_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
		if err := wantSignal(c2, syscall.SIGUSR1); err != nil {
			return err
		}
		if err := wantNoSignal(c1); err != nil {
			return fmt.Errorf("a stopped channel: %w", err)
		}
		return nil
	})
	if out != "" {
		t.Fatal(out)
	}
}

// slowRelay makes the relay take 300ms over each SIGINT and SIGQUIT, so that a test
// fails if Launch doesn't wait for it: the relay would then judge a
// signal by whether an editor runs when it gets to it, not when the signal
// arrived.
func slowRelay() {
	hook := func(sig os.Signal) {
		// Only the signals judged by whether an editor runs: the runtime
		// sends itself others, such as SIGURG, too often to slow down.
		if sig == syscall.SIGINT || sig == syscall.SIGQUIT {
			time.Sleep(300 * time.Millisecond)
		}
	}
	testHookBeforeRelay.Store(&hook)
}

// wantSignal checks that c receives sig within 5 seconds.
func wantSignal(c <-chan os.Signal, sig os.Signal) error {
	select {
	case got := <-c:
		if got != sig {
			return fmt.Errorf("got %v, want %v", got, sig)
		}
		return nil
	case <-time.After(5 * time.Second):
		return fmt.Errorf("didn't get %v", sig)
	}
}

// wantSignalExcept is wantSignal, skipping any of ignore.
func wantSignalExcept(c <-chan os.Signal, sig os.Signal, ignore ...os.Signal) error {
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-c:
			if slicesContains(ignore, got) {
				continue
			}
			if got != sig {
				return fmt.Errorf("got %v, want %v", got, sig)
			}
			return nil
		case <-deadline:
			return fmt.Errorf("didn't get %v", sig)
		}
	}
}

// wantNoSignalExcept is wantNoSignal, skipping any of ignore.
func wantNoSignalExcept(c <-chan os.Signal, ignore ...os.Signal) error {
	deadline := time.After(time.Second)
	for {
		select {
		case got := <-c:
			if slicesContains(ignore, got) {
				continue
			}
			return fmt.Errorf("got %v, want nothing", got)
		case <-deadline:
			return nil
		}
	}
}

func slicesContains(sigs []os.Signal, sig os.Signal) bool {
	for _, s := range sigs {
		if s == sig {
			return true
		}
	}
	return false
}

// wantNoSignal checks that c receives nothing for a while: longer than
// slowRelay's delay, so that a signal the relay gets to late, and relays
// by mistake, still arrives in time to fail the test.
func wantNoSignal(c <-chan os.Signal) error {
	select {
	case got := <-c:
		return fmt.Errorf("got %v, want nothing", got)
	case <-time.After(time.Second):
		return nil
	}
}

// wantKilledBy checks that err is from an editor that sig killed.
func wantKilledBy(err error, sig syscall.Signal) error {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return fmt.Errorf("got err %v, want *exec.ExitError", err)
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != sig {
		return fmt.Errorf("the process didn't die from %v: %v", sig, err)
	}
	return nil
}

// waitForFiles waits up to 5 seconds for every one of paths to exist.
func waitForFiles(paths ...string) error {
	deadline := time.Now().Add(5 * time.Second)
	for _, p := range paths {
		for {
			if _, err := os.Stat(p); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s didn't appear", p)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return nil
}

// launchAndCtrlC is launchAndInterrupt with SIGINT, as from a Ctrl-C.
func launchAndCtrlC(script string) error {
	return launchAndInterrupt(syscall.SIGINT, script)
}

// launchAndInterrupt launches an editor that runs script, waits until it
// has started, then sends sig to this process and to the editor, as the
// terminal does for a Ctrl-C (SIGINT) or Ctrl-\\ (SIGQUIT). It returns
// Launch's error.
func launchAndInterrupt(sig syscall.Signal, script string) error {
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

	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			// echo writes the pid and newline in one write, so a line
			// ending in a newline is the whole pid.
			if b, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(b), "\n") {
				var pid int
				if _, err = fmt.Sscan(string(b), &pid); err == nil && pid > 0 {
					_ = syscall.Kill(os.Getpid(), sig)
					_ = syscall.Kill(pid, sig)
					return
				}
			}
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()

	return ed.Launch(path)
}

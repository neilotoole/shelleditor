package shelleditor

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/moby/term"
)

// trappedSignals are the signals that runEditor handles while the editor
// runs, instead of letting them terminate the process.
var trappedSignals = []os.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT}

// isForwarded reports whether sig is passed on to the editor. SIGINT and
// SIGQUIT are not: when they come from the terminal, the editor, which is
// in the foreground process group, already receives them. This matches
// what git and system(3) do.
func isForwarded(sig os.Signal) bool {
	return sig == syscall.SIGTERM || sig == syscall.SIGHUP
}

// runEditor starts cmd and waits for it to exit. It saves the terminal
// state first and restores it afterward, and handles termination signals
// as described by Editor.Launch.
func runEditor(cmd *exec.Cmd) error {
	restore, err := saveTerminalState()
	if err != nil {
		return err
	}
	defer restore()

	var sigs []os.Signal
	for _, sig := range trappedSignals {
		if !signal.Ignored(sig) {
			sigs = append(sigs, sig)
		}
	}
	sigCh := make(chan os.Signal, 1)
	if len(sigs) > 0 {
		signal.Notify(sigCh, sigs...)
		defer signal.Stop(sigCh)
	}

	if err = cmd.Start(); err != nil {
		return err
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case sig := <-sigCh:
				if !isForwarded(sig) {
					continue
				}
				err := cmd.Process.Signal(sig)
				if err != nil && !errors.Is(err, os.ErrProcessDone) {
					// Windows supports only Kill.
					_ = cmd.Process.Kill()
				}
			}
		}
	}()

	return cmd.Wait()
}

// saveTerminalState saves the state of the terminal on stdin or, if stdin
// is not a terminal, of /dev/tty. The returned restore func restores that
// state. If there is no terminal, restore does nothing.
func saveTerminalState() (restore func(), err error) {
	noop := func() {}
	fd, isTerminal := term.GetFdInfo(os.Stdin)

	var tty *os.File
	if !isTerminal {
		if tty, err = os.Open("/dev/tty"); err != nil {
			return noop, nil //nolint:nilerr // No terminal to protect.
		}
		fd = tty.Fd()
		isTerminal = term.IsTerminal(fd)
	}
	closeTTY := func() {
		if tty != nil {
			_ = tty.Close()
		}
	}
	if !isTerminal {
		closeTTY()
		return noop, nil
	}

	state, err := term.SaveState(fd)
	if err != nil {
		closeTTY()
		return noop, err
	}
	return func() {
		_ = term.RestoreTerminal(fd, state)
		closeTTY()
	}, nil
}

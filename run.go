package shelleditor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync/atomic"
	"syscall"

	"github.com/moby/term"
)

// running counts the editors that runEditor is running, in any goroutine.
var running atomic.Int32

// Running reports whether Launch or LaunchTempFile is running an editor,
// in any goroutine.
//
// For a program's own signal handler, use Notify rather than checking
// Running: Running is checked when the handler gets to a signal, not when
// the signal arrived, so a Ctrl-C that quits the editor can reach the
// handler after Running is false.
func Running() bool {
	return running.Load() > 0
}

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

	// A Ctrl-C that arrived before the editor started is the program's:
	// let Notify relay it before Running is true. Doing that before
	// runEditor listens for signals also keeps the barrier from handing
	// sigCh a signal from before. One that arrives while the editor runs
	// is the editor's: let Notify drop it before Running is false, which
	// happens last, after the terminal is restored. Only after an editor
	// that started is there a Ctrl-C to wait for.
	relay.setRunning(1, false)
	started := false
	defer func() {
		relay.setRunning(-1, started)
	}()
	defer restore()

	var sigs []os.Signal
	for _, sig := range trappedSignals {
		if !signal.Ignored(sig) {
			sigs = append(sigs, sig)
		}
	}
	// The buffer holds signals that arrive between the editor exiting and
	// signal.Stop, so they are still reported.
	sigCh := make(chan os.Signal, 8)
	if len(sigs) > 0 {
		signal.Notify(sigCh, sigs...)
	}

	if err = cmd.Start(); err != nil {
		signal.Stop(sigCh)
		return err
	}
	started = true

	// received is the first forwarded signal. Only the goroutine writes it
	// until it exits.
	var received os.Signal
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		for {
			select {
			case <-done:
				return
			case sig := <-sigCh:
				if !isForwarded(sig) {
					continue
				}
				if received == nil {
					received = sig
				}
				forwardSignal(cmd.Process, sig)
			}
		}
	}()

	err = cmd.Wait()
	signal.Stop(sigCh)
	close(done)
	<-exited
	for drained := false; !drained; {
		select {
		case sig := <-sigCh:
			if isForwarded(sig) && received == nil {
				received = sig
			}
		default:
			drained = true
		}
	}

	if received != nil {
		// The editor may have exited successfully in response to the
		// signal, so report the signal: the edit may be incomplete.
		if err != nil {
			return fmt.Errorf("received %v while the editor was running: %w", received, err)
		}
		return fmt.Errorf("received %v while the editor was running", received)
	}
	return err
}

// forwardSignal sends sig to p. Windows supports only Kill, so there, if
// sending sig fails, forwardSignal kills p.
func forwardSignal(p *os.Process, sig os.Signal) {
	err := p.Signal(sig)
	if err != nil && runtime.GOOS == "windows" && !errors.Is(err, os.ErrProcessDone) {
		_ = p.Kill()
	}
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

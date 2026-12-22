package shelleditor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/moby/term"
)

// running counts the editors that runEditor is running, in any goroutine.
var running atomic.Int32

// interruptMu guards interrupts and claimed, and the last decrement of
// running, so that IsEditorSignal sees them change together.
var interruptMu sync.Mutex

// interrupts counts the SIGINT and SIGQUIT signals that runEditor has
// received while running an editor, by signal; claimed counts those that
// IsEditorSignal has reported as the editor's. Kept per signal, so that a
// signal the program doesn't listen for can't use up another's count.
var (
	interrupts = map[os.Signal]uint64{}
	claimed    = map[os.Signal]uint64{}
)

// Running reports whether Launch or LaunchTempFile is running an editor,
// in any goroutine.
//
// To decide whether a SIGINT that the program's own handler received is
// the editor's, use IsEditorSignal, not Running. Running is checked when
// the handler gets to the signal, not when the signal arrived, so a Ctrl-C
// that quits the editor can reach the handler after Running is false.
func Running() bool {
	return running.Load() > 0
}

// IsEditorSignal reports whether sig, received by the program's own signal
// handler, belongs to an editor that Launch or LaunchTempFile runs: a
// SIGINT or SIGQUIT that arrived while the editor ran, such as from a
// Ctrl-C in the editor. The handler should then leave it to the editor:
//
//	for sig := range sigCh {
//		if shelleditor.IsEditorSignal(sig) {
//			continue // A Ctrl-C in the editor: the editor decides.
//		}
//		cancel()
//		return
//	}
//
// Unlike Running, IsEditorSignal is right even when the handler gets to
// the signal after the editor has exited, as it can when the Ctrl-C quits
// the editor: Launch counts each such signal it receives, and
// IsEditorSignal reports one as the editor's for each that the handler
// hasn't yet claimed.
//
// Call IsEditorSignal once for each signal the handler receives, from one
// handler only, and notify the handler's channel before Launch runs, with
// a buffer, so that it gets every signal Launch gets. It always returns
// false for signals other than SIGINT and SIGQUIT.
func IsEditorSignal(sig os.Signal) bool {
	if !isInterrupt(sig) {
		return false
	}
	interruptMu.Lock()
	defer interruptMu.Unlock()
	if running.Load() > 0 || interrupts[sig] > claimed[sig] {
		claimed[sig]++
		return true
	}
	return false
}

// isInterrupt reports whether sig is SIGINT or SIGQUIT, the signals that a
// terminal sends to the editor as well as the program.
func isInterrupt(sig os.Signal) bool {
	return sig == syscall.SIGINT || sig == syscall.SIGQUIT
}

// countInterrupt records that runEditor received sig, if it's SIGINT or
// SIGQUIT.
func countInterrupt(sig os.Signal) {
	if !isInterrupt(sig) {
		return
	}
	interruptMu.Lock()
	interrupts[sig]++
	interruptMu.Unlock()
}

// startRunning marks an editor as running. When none was, it drops any
// count left from earlier editors that no handler claimed, such as for a
// signal the program doesn't listen for, so that it can't make a later
// signal look like the editor's.
func startRunning() {
	interruptMu.Lock()
	defer interruptMu.Unlock()
	if running.Add(1) == 1 {
		for sig, n := range interrupts {
			claimed[sig] = n
		}
	}
}

// stopRunning marks an editor as no longer running. When it was the last,
// it drops claims beyond the count, from signals the handler got while the
// editor ran but Launch didn't, such as one that arrived just before
// Launch started listening.
func stopRunning() {
	interruptMu.Lock()
	defer interruptMu.Unlock()
	if running.Add(-1) == 0 {
		for sig, n := range claimed {
			claimed[sig] = min(n, interrupts[sig])
		}
	}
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
	var sigs []os.Signal
	for _, sig := range trappedSignals {
		if !signal.Ignored(sig) {
			sigs = append(sigs, sig)
		}
	}
	// The buffer holds signals that arrive between the editor exiting and
	// signal.Stop, so they are still reported and counted, and a few that
	// arrive in a burst before the goroutine below reads them.
	sigCh := make(chan os.Signal, 8)
	if len(sigs) > 0 {
		signal.Notify(sigCh, sigs...)
	}

	// Running is true from after runEditor starts listening for signals,
	// so that every SIGINT a handler gets while Running is true is counted,
	// until it has stopped listening, counted the last of them, and
	// restored the terminal. Deferred first, stopRunning runs last.
	startRunning()
	defer stopRunning()

	restore, err := saveTerminalState()
	if err != nil {
		signal.Stop(sigCh)
		return err
	}
	defer restore()

	if err = cmd.Start(); err != nil {
		signal.Stop(sigCh)
		return err
	}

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
					countInterrupt(sig)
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
			if !isForwarded(sig) {
				countInterrupt(sig)
			} else if received == nil {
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

package shelleditor

import (
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
)

// Notify is like signal.Notify, for a program that launches editors with
// Launch or LaunchTempFile: it relays the signals sig to c, or every
// signal if there are none, except the editor's. Use it in place of
// signal.Notify for the program's own handler, such as one that cancels
// the program on Ctrl-C:
//
//	sigCh := make(chan os.Signal, 1)
//	shelleditor.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
//	go func() {
//		<-sigCh
//		cancel()
//	}()
//
// A signal is the editor's if it's SIGINT or SIGQUIT, and arrives while an
// editor runs: a Ctrl-C or Ctrl-\ in the editor. The terminal sends those
// to the editor as well as the program, and the editor decides what to do
// with them, as with git. Other signals, such as SIGTERM, are always
// relayed. Notify keeps that straight even when the Ctrl-C quits the
// editor: Launch doesn't return until the signals that arrived while the
// editor ran have been dropped, and those that arrived before it started
// have been relayed.
//
// As with signal.Notify, Notify doesn't block sending to c, so c should
// have a buffer, and it can be called more than once for the same c to add
// signals. Stop stops the relay to c.
func Notify(c chan<- os.Signal, sig ...os.Signal) {
	if c == nil {
		panic("shelleditor: Notify using nil channel")
	}
	relay.notify(c, sig)
}

// Stop stops Notify relaying signals to c. When Stop returns, c receives
// no more signals.
func Stop(c chan<- os.Signal) {
	relay.stop(c)
}

// relay is the one subscription behind Notify and Stop.
var relay = &signalRelay{subs: map[chan<- os.Signal][]os.Signal{}}

// signalRelay receives signals on in, from signal.Notify, and sends each
// to the channels subscribed to it, except the editor's.
type signalRelay struct {
	// in receives the signals that any subscriber wants. Its buffer holds
	// the signals that arrive while the goroutine is busy.
	in chan os.Signal

	// flushes asks the goroutine to relay or drop every signal already in
	// in, then close the channel sent.
	flushes chan chan struct{}

	// subs maps each subscribed channel to its signals; none means all.
	subs map[chan<- os.Signal][]os.Signal

	mu sync.Mutex
}

// notify adds sigs to c's subscription, starting the relay if need be.
func (r *signalRelay) notify(c chan<- os.Signal, sigs []os.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.in == nil {
		r.in = make(chan os.Signal, 32)
		r.flushes = make(chan chan struct{})
		go r.run()
	}
	if cur, ok := r.subs[c]; (ok && len(cur) == 0) || len(sigs) == 0 {
		r.subs[c] = nil // Every signal.
		signal.Notify(r.in)
		return
	}
	r.subs[c] = append(slices.Clone(r.subs[c]), sigs...)
	signal.Notify(r.in, sigs...)
}

// stop removes c's subscription. Holding r.mu, it can't race with a send
// to c, so c receives nothing once it returns. Once no channel is
// subscribed, in stops receiving signals, so their default behavior
// returns. Until then, in keeps every signal it had: os/signal can't take
// some signals off a channel without a moment when none is caught, and a
// SIGINT then would stop the program.
func (r *signalRelay) stop(c chan<- os.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.subs[c]; !ok {
		return
	}
	delete(r.subs, c)
	if len(r.subs) == 0 {
		signal.Stop(r.in)
	}
}

// run relays signals from in until the program exits, and handles flushes.
func (r *signalRelay) run() {
	for {
		select {
		case sig := <-r.in:
			r.send(sig)
		case done := <-r.flushes:
			for drained := false; !drained; {
				select {
				case sig := <-r.in:
					r.send(sig)
				default:
					drained = true
				}
			}
			close(done)
		}
	}
}

// testHookBeforeRelay, if set, runs before the relay handles each signal.
// Tests use it to make the relay slow, as a busy program's can be.
var testHookBeforeRelay func()

// send relays sig to its subscribers, unless it's the editor's.
func (r *signalRelay) send(sig os.Signal) {
	if testHookBeforeRelay != nil {
		testHookBeforeRelay()
	}
	if (sig == syscall.SIGINT || sig == syscall.SIGQUIT) && Running() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for c, sigs := range r.subs {
		if len(sigs) == 0 || slices.Contains(sigs, sig) {
			select {
			case c <- sig:
			default:
			}
		}
	}
}

// flush returns once every signal the process has received so far has
// been relayed or dropped. runEditor calls it before Running changes, so
// that a signal is judged by whether an editor ran when it arrived, not
// when the relay got to it.
func (r *signalRelay) flush() {
	r.mu.Lock()
	in, flushes := r.in, r.flushes
	var sig os.Signal
	for _, sigs := range r.subs {
		if len(sigs) > 0 {
			sig = sigs[0]
		} else {
			sig = syscall.SIGINT
		}
		break
	}
	r.mu.Unlock()
	if in == nil || sig == nil {
		return // Nothing subscribed: nothing to relay.
	}

	// signal.Stop waits until the signals the process has received are
	// delivered to every notified channel, in included. Notifying for a
	// signal that in already has doesn't change how it's handled.
	barrier := make(chan os.Signal, 1)
	signal.Notify(barrier, sig)
	signal.Stop(barrier)

	done := make(chan struct{})
	flushes <- done
	<-done
}

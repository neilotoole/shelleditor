package shelleditor

import (
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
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
// editor ran have been dropped, and doesn't start the editor until those
// that arrived before have been relayed. That's best effort right at the
// edges: a signal that arrives as an editor starts or exits, or that the
// program's own thread is slow to handle on a heavily loaded system, may
// be judged either way.
//
// As with signal.Notify, Notify doesn't block sending to c, so c should
// have a buffer; it can be called more than once for the same c to add
// signals; and it ignores signals that os/signal doesn't support. Stop
// stops the relay to c.
//
// Notify works through os/signal, so the program's own calls affect it:
// signal.Ignore or signal.Reset of a signal also stops Notify relaying
// it, until Notify is called for it again; and a channel also passed to
// signal.Notify gets the editor's signals from os/signal directly, while
// signal.Stop doesn't stop Notify's relay to it.
func Notify(c chan<- os.Signal, sig ...os.Signal) {
	if c == nil {
		panic("shelleditor: Notify using nil channel")
	}
	relay.notify(c, sig)
}

// Stop stops Notify relaying signals to c. Like signal.Stop, it relays a
// signal already received before it returns, and c receives no more
// signals after that; and once no channel is notified of a signal, Go
// stops catching it.
func Stop(c chan<- os.Signal) {
	relay.stop(c)
}

// relay holds the subscriptions that Notify makes.
var relay = &signalRelay{subs: map[chan<- os.Signal]*subscription{}}

// signalRelay holds a subscription for each channel passed to Notify.
type signalRelay struct {
	// subs maps each channel passed to Notify to its subscription.
	subs map[chan<- os.Signal]*subscription

	// mu guards subs. setRunning holds it throughout, so that
	// subscriptions don't change while it waits for them, or before
	// Running changes.
	mu sync.Mutex
}

// subscription relays the signals one channel was notified of. Each has
// its own os/signal channel, so that os/signal's own rules apply to it:
// its own buffer, and Stop returning a signal to its default behavior
// once no channel wants it.
type subscription struct {
	// c is the channel passed to Notify.
	c chan<- os.Signal

	// in receives the signals c was notified of, from signal.Notify.
	in chan os.Signal

	// flushes asks run to relay or drop the signals already in in, then
	// close the channel sent.
	flushes chan chan struct{}

	// quit ends run.
	quit chan struct{}

	// mu guards stopped and the send to c, so that once Stop has set
	// stopped, c receives nothing more.
	mu sync.Mutex

	// wantINT and wantQUIT record whether c was notified of SIGINT and
	// SIGQUIT, the signals judged by whether an editor runs. os/signal
	// keeps track of the rest.
	wantINT  bool
	wantQUIT bool
	stopped  bool
}

// notify adds sigs to c's subscription, making one if need be. It passes
// every signal on to signal.Notify, which ignores nil, duplicate and
// unsupported signals, and re-enables one the program has reset.
func (r *signalRelay) notify(c chan<- os.Signal, sigs []os.Signal) {
	if len(sigs) > 0 && allNil(sigs) {
		return // As with signal.Notify, no signals to relay.
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.subs[c]
	if s == nil {
		// in's buffer is at least c's, so that the relay doesn't drop a
		// signal that c has room for.
		s = &subscription{
			c:       c,
			in:      make(chan os.Signal, max(cap(c), 8)),
			flushes: make(chan chan struct{}),
			quit:    make(chan struct{}),
		}
		r.subs[c] = s
		go s.run()
	}
	if len(sigs) == 0 {
		s.wantINT, s.wantQUIT = true, true
		signal.Notify(s.in)
		return
	}
	for _, sig := range sigs {
		// Comparing with a signal of another type is false, even for an
		// os.Signal whose own type can't be compared.
		switch sig {
		case syscall.SIGINT:
			s.wantINT = true
		case syscall.SIGQUIT:
			s.wantQUIT = true
		}
	}
	signal.Notify(s.in, sigs...)
}

// allNil reports whether every one of sigs is nil.
func allNil(sigs []os.Signal) bool {
	for _, sig := range sigs {
		if sig != nil {
			return false
		}
	}
	return true
}

// stop ends c's subscription. As signal.Stop does, it first relays the
// signals already received, then makes sure nothing more reaches c.
func (r *signalRelay) stop(c chan<- os.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.subs[c]
	if s == nil {
		return
	}
	delete(r.subs, c)
	signal.Stop(s.in) // Waits until os/signal is done delivering to in.
	s.flush()
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	close(s.quit)
}

// setRunning adds delta to the count of editors that Running reports,
// once the signals the Go runtime has received so far have been relayed or
// dropped. runEditor calls it as an editor starts and exits, so that a
// signal is judged by whether an editor ran when it arrived, not when the
// relay got to it. It holds r.mu throughout, so that a channel notified
// meanwhile can't get a signal judged by the wrong side of the change.
// Only SIGINT and SIGQUIT are judged that way, so if no channel wants
// either, there's nothing to relay first.
//
// The barrier below covers only signals the runtime has received, not
// one the OS has sent but no thread has handled yet. A Ctrl-C reaches the
// editor and the program at once, and the editor can exit, and Launch get
// here, before the program's thread handles it. With settle, setRunning
// first pauses briefly to let it arrive; runEditor asks for that after an
// editor it started exits.
func (r *signalRelay) setRunning(delta int32, settle bool) {
	if settle && r.barrierSignal() != nil {
		time.Sleep(settleDelay)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	defer running.Add(delta)

	sig := r.barrierSignalLocked()
	if sig == nil {
		return
	}
	// signal.Stop waits until os/signal has delivered every signal the
	// runtime has received, to every channel, the subscriptions' included,
	// whichever signal the barrier names. A subscription holds sig, and
	// r.mu keeps it from being stopped meanwhile, so notifying another
	// channel of it doesn't change how it's handled.
	barrier := make(chan os.Signal, 1)
	signal.Notify(barrier, sig)
	signal.Stop(barrier)

	for _, s := range r.subs {
		s.flush()
	}
}

// barrierSignal returns barrierSignalLocked's signal, taking r.mu.
func (r *signalRelay) barrierSignal() os.Signal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.barrierSignalLocked()
}

// barrierSignalLocked returns SIGINT or SIGQUIT, whichever a subscription
// wants and the program doesn't ignore, or nil if neither. r.mu is held.
func (r *signalRelay) barrierSignalLocked() os.Signal {
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGQUIT} {
		if signal.Ignored(sig) {
			continue
		}
		for _, s := range r.subs {
			if (sig == syscall.SIGINT && s.wantINT) || (sig == syscall.SIGQUIT && s.wantQUIT) {
				return sig
			}
		}
	}
	return nil
}

// flush has run relay or drop the signals already in in, and waits for it.
func (s *subscription) flush() {
	done := make(chan struct{})
	s.flushes <- done
	<-done
}

// run relays signals from in until Stop, and handles flushes. A flush
// handles only the signals already in in when it starts, so a stream of
// signals can't hold it up.
func (s *subscription) run() {
	for {
		select {
		case <-s.quit:
			return
		case sig := <-s.in:
			s.send(sig)
		case done := <-s.flushes:
			for n := len(s.in); n > 0; n-- {
				s.send(<-s.in)
			}
			close(done)
		}
	}
}

// settleDelay is how long setRunning pauses, with settle, for signals the OS
// has sent to arrive. It's far longer than a thread takes to be scheduled
// to handle a signal, and too short for a person to notice.
const settleDelay = 25 * time.Millisecond

// testHookBeforeRelay, if set, runs before the relay handles each signal.
// Tests use it to make the relay slow, as a busy program's can be.
var testHookBeforeRelay atomic.Pointer[func(os.Signal)]

// send relays sig to s.c, unless it's the editor's or s is stopped.
func (s *subscription) send(sig os.Signal) {
	if hook := testHookBeforeRelay.Load(); hook != nil {
		(*hook)(sig)
	}
	if (sig == syscall.SIGINT || sig == syscall.SIGQUIT) && Running() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	select {
	case s.c <- sig:
	default:
	}
}

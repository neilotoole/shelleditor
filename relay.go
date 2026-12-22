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
// that arrived before have been relayed. A signal that arrives at the very
// moment an editor starts or exits may be judged either way.
//
// As with signal.Notify, Notify doesn't block sending to c, so c should
// have a buffer; it can be called more than once for the same c to add
// signals; and it ignores signals that os/signal doesn't support. Stop
// stops the relay to c.
func Notify(c chan<- os.Signal, sig ...os.Signal) {
	if c == nil {
		panic("shelleditor: Notify using nil channel")
	}
	relay.notify(c, sig)
}

// Stop stops Notify relaying signals to c. When Stop returns, c receives
// no more signals. As with signal.Stop, a signal that no channel is
// notified of any more returns to its default behavior.
func Stop(c chan<- os.Signal) {
	relay.stop(c)
}

// relay holds the subscriptions that Notify makes.
var relay = &signalRelay{subs: map[chan<- os.Signal]*subscription{}}

// signalRelay holds a subscription for each channel passed to Notify.
type signalRelay struct {
	// subs maps each channel passed to Notify to its subscription.
	subs map[chan<- os.Signal]*subscription

	// mu guards subs. flush holds it throughout, so that subscriptions
	// don't change while it waits for them.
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

	// sigs are the signals c was notified of, unless all is true.
	sigs map[os.Signal]struct{}

	// flushes asks run to relay or drop the signals already in in, then
	// close the channel sent.
	flushes chan chan struct{}

	// quit ends run.
	quit chan struct{}

	// mu guards stopped and the send to c, so that once Stop has set
	// stopped, c receives nothing more.
	mu sync.Mutex

	all     bool
	stopped bool
}

// notify adds sigs to c's subscription, making one if need be.
func (r *signalRelay) notify(c chan<- os.Signal, sigs []os.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.subs[c]
	if s == nil {
		s = &subscription{
			c:       c,
			in:      make(chan os.Signal, 8),
			sigs:    map[os.Signal]struct{}{},
			flushes: make(chan chan struct{}),
			quit:    make(chan struct{}),
		}
		r.subs[c] = s
		go s.run()
	}
	if len(sigs) == 0 {
		s.all = true
		signal.Notify(s.in)
		return
	}
	var added []os.Signal
	for _, sig := range sigs {
		if _, ok := s.sigs[sig]; ok || sig == nil {
			continue
		}
		s.sigs[sig] = struct{}{}
		added = append(added, sig)
	}
	if len(added) > 0 {
		signal.Notify(s.in, added...)
	}
}

// stop ends c's subscription. A signal still waiting in it is dropped, so
// it can't reach a channel notified later.
func (r *signalRelay) stop(c chan<- os.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.subs[c]
	if s == nil {
		return
	}
	delete(r.subs, c)
	signal.Stop(s.in)
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	close(s.quit)
}

// flush returns once the signals that the Go runtime has received so far
// have been relayed or dropped. runEditor calls it before Running changes,
// so that a signal is judged by whether an editor ran when it arrived, not
// when the relay got to it. Only SIGINT and SIGQUIT are judged that way,
// so if no channel wants either, there's nothing to do.
//
// The barrier below covers only signals the runtime has received, not
// one the OS has sent but no thread has handled yet. A Ctrl-C reaches the
// editor and the program at once, and the editor can exit, and Launch get
// here, before the program's thread handles it. With settle, flush first
// pauses briefly to let it arrive; runEditor asks for that after the
// editor exits.
func (r *signalRelay) flush(settle bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var barrierSig os.Signal
	for _, s := range r.subs {
		if s.wants(syscall.SIGINT) {
			barrierSig = syscall.SIGINT
			break
		}
		if s.wants(syscall.SIGQUIT) {
			barrierSig = syscall.SIGQUIT
			break
		}
	}
	if barrierSig == nil || signal.Ignored(barrierSig) {
		return
	}
	if settle {
		time.Sleep(settleDelay)
	}

	// signal.Stop waits until os/signal has delivered every signal the
	// runtime has received, to every channel, the subscriptions' included.
	// A subscription holds barrierSig, and r.mu keeps it from being
	// stopped meanwhile, so notifying another channel of it doesn't change
	// how it's handled.
	barrier := make(chan os.Signal, 1)
	signal.Notify(barrier, barrierSig)
	signal.Stop(barrier)

	for _, s := range r.subs {
		done := make(chan struct{})
		s.flushes <- done
		<-done
	}
}

// wants reports whether s relays sig.
func (s *subscription) wants(sig os.Signal) bool {
	_, ok := s.sigs[sig]
	return s.all || ok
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

// settleDelay is how long flush pauses, with settle, for signals the OS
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

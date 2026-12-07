// Package run is "askpw run": it runs the command on a PTY, detects password prompts,
// and writes the answers given on the web page.
package run

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/s8a-uk/web-askpass/internal/access"
	"github.com/s8a-uk/web-askpass/internal/config"
	"github.com/s8a-uk/web-askpass/internal/msg"
	"github.com/s8a-uk/web-askpass/internal/notify"
	"github.com/s8a-uk/web-askpass/internal/tunnel"
	"github.com/s8a-uk/web-askpass/internal/web"
)

// Exit codes besides the command's own.
const (
	codeStopped     = 124 // timeout, max_repeats, max_inputs, publish_failed
	codeError       = 125 // askpw itself; the command did not start
	codeCannotRun   = 126
	codeNotFound    = 127
	killAfter       = 10 * time.Second
	drainAfterExit  = time.Second
	readBufferBytes = 4096
)

type state int

const (
	running state = iota
	publishing
	waiting
	stopping
)

var stateNames = [...]string{"running", "publishing", "waiting", "stopping"}

type publishResult struct {
	tun *tunnel.Tunnel
	err error
}

// runner is one run of the command. Only the loop goroutine touches its fields.
type runner struct {
	cfg       config.Config
	host      string
	tokenFile string
	promptRe  *regexp.Regexp
	master    *os.File
	cmd       *exec.Cmd
	exited    chan struct{} // closed when the command has been reaped
	chunks    chan []byte   // PTY output; nil once closed
	notifier  *notify.Notifier
	ctx       context.Context // canceled by stop: aborts publishing
	cancel    context.CancelFunc

	st       state
	reason   string // done reason; final once stopped
	stopped  bool
	firstSig syscall.Signal
	sigCount int

	tail        []byte // recent output, for prompt detection
	prompts     promptCounter
	prompt      string // the prompt being asked
	echo        bool   // its echo state
	echoSkipped string // last echo-on prompt logged with --verbose
	filter      echoFilter

	sess      *web.Session
	answers   <-chan []byte
	listening bool               // sess is published
	published chan publishResult // publishing is under way
	tun       *tunnel.Tunnel     // of sess
	tunExited <-chan struct{}    // nil when its exit is expected
	closing   chan struct{}      // closed when an unpublished page and its tunnel have stopped

	quiet     *time.Timer // output_idle
	idle      *time.Timer // unpublish_after, running only while published and not waiting
	idleC     <-chan time.Time
	deadline  *time.Timer // input_timeout of the prompt being asked
	deadlineC <-chan time.Time
	killC     <-chan time.Time
}

// Main runs argv and returns the exit code.
func Main(cfg config.Config, argv []string) int {
	r := &runner{cfg: cfg, reason: "exit", tokenFile: filepath.Join(cfg.Dir, "tunnel-token"),
		promptRe: regexp.MustCompile(cfg.Prompt)} // checked by config
	if cfg.Publish == "cloudflared" {
		if err := tunnel.Check(cfg.Cloudflared, r.tokenFile); err != nil {
			log.Print(err)
			return codeError
		}
	}
	master, slave, err := openPTY()
	if err != nil {
		log.Print(msg.T("run.pty_failed", err))
		return codeError
	}
	r.master = master

	r.host, _ = os.Hostname()
	id := make([]byte, 4)
	rand.Read(id)
	r.notifier = notify.New(cfg.NotifyCmd, cfg.NotifyTimeout,
		map[string]any{"session": hex.EncodeToString(id), "label": cfg.Label, "host": r.host})

	// Signals are caught before the command starts, so none is lost.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	defer signal.Stop(sigs)
	// Without a handler, a closed stdout pipe kills askpw with SIGPIPE and skips the clean-up.
	// Notify, not Ignore: an ignored signal would be inherited by the command.
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)

	r.cmd, err = startCommand(argv, slave)
	if err != nil {
		master.Close()
		log.Print(msg.T("run.start_failed", err))
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return r.done(codeNotFound, "exit")
		}
		return r.done(codeCannotRun, "exit")
	}
	r.exited = make(chan struct{})
	go func() { r.cmd.Wait(); close(r.exited) }()
	r.chunks = make(chan []byte)
	quitReader := make(chan struct{})
	go readPTY(master, r.chunks, quitReader)

	r.ctx, r.cancel = context.WithCancel(context.Background())
	defer r.cancel()
	r.sess = r.newSession()
	r.answers = r.sess.Answers()
	r.quiet = time.NewTimer(cfg.OutputIdle)
	defer r.quiet.Stop()
	r.idle = time.NewTimer(time.Hour)
	r.idle.Stop()
	defer r.idle.Stop()

	r.loop(sigs)
	close(quitReader)
	master.Close()
	return r.finish()
}

// readPTY sends the command's output to chunks until the PTY is closed or quit is closed.
func readPTY(master *os.File, chunks chan<- []byte, quit <-chan struct{}) {
	defer close(chunks)
	for {
		b := make([]byte, readBufferBytes)
		n, err := master.Read(b)
		if n > 0 {
			select {
			case chunks <- b[:n]:
			case <-quit:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// loop handles events until the command has exited and its output is read.
func (r *runner) loop(sigs <-chan os.Signal) {
	for {
		select {
		case c, ok := <-r.chunks:
			if !ok {
				r.chunks = nil
				continue
			}
			r.onChunk(c)
		case <-r.quiet.C:
			r.onOutputIdle()
		case <-r.closing:
			r.onClosed()
		case <-r.idleC:
			r.idleC = nil
			r.unpublish()
		case res := <-r.published:
			r.onPublished(res)
		case v := <-r.answers:
			r.onAnswer(v)
		case <-r.deadlineC:
			r.deadlineC = nil
			log.Print(msg.T("run.stop.timeout"))
			r.stop("timeout")
		case <-r.tunExited:
			r.tunExited = nil
			log.Print(msg.T("run.stop.tunnel_exit"))
			r.logTunnel(r.tun)
			r.stop("publish_failed")
		case sig := <-sigs:
			r.onSignal(sig.(syscall.Signal))
		case <-r.killC:
			r.killC = nil
			r.killCommand()
		case <-r.exited:
			r.cancel() // stop publishing now; finish takes what was started
			r.drain()
			return
		}
	}
}

// onChunk shows the command's output. Output alone does not end the wait (a program may log while
// it reads a password), but echo turned on again means the command no longer reads a secret (it gave up,
// for example): the prompt is withdrawn so that a late answer does not reach what reads the terminal next.
func (r *runner) onChunk(c []byte) {
	r.output(c)
	r.quiet.Reset(r.cfg.OutputIdle)
	if r.st == waiting && r.echoTurnedOn() {
		log.Print(msg.T("run.withdrawn", r.prompt))
		r.withdraw()
	}
}

// echoTurnedOn reports whether echo is on now although it was off when the prompt was detected.
func (r *runner) echoTurnedOn() bool { return !r.echo && echoOn(r.master) }

// withdraw stops asking and goes back to watching the output.
func (r *runner) withdraw() {
	r.sess.Withdraw()
	r.deadline.Stop()
	r.deadlineC = nil
	r.setState(running)
	r.startIdle()
}

// onOutputIdle checks the output once it has stopped for output_idle. New output restarts the timer,
// so the same tail is not checked again unless ECHO may still change.
func (r *runner) onOutputIdle() {
	if r.st != running {
		return
	}
	p := lastLine(string(stripANSI(r.tail)))
	if !r.promptRe.MatchString(p) { // matched against the last line only, as the README says
		return
	}
	echo := echoOn(r.master)
	if echo && !r.cfg.AllowEcho {
		r.quiet.Reset(r.cfg.OutputIdle) // ECHO may be turned off just after the prompt is written
		if r.cfg.Verbose && p != r.echoSkipped {
			r.echoSkipped = p
			log.Print(msg.T("run.echo_on", p))
		}
		return
	}
	r.echo, r.prompt = echo, p
	r.prompts.see(p)
	if r.cfg.MaxInputs > 0 && r.prompts.kinds > r.cfg.MaxInputs {
		log.Print(msg.T("run.stop.max_inputs", r.cfg.MaxInputs))
		r.stop("max_inputs")
		return
	}
	if r.prompts.count > r.cfg.MaxRepeats {
		log.Print(msg.T("run.stop.max_repeats", r.cfg.MaxRepeats))
		r.stop("max_repeats")
		return
	}
	r.stopIdle()
	switch {
	case r.listening:
		r.ask()
	case r.closing != nil: // publish again once the old page has let go of the port (onClosed)
		r.setState(publishing)
	default:
		r.startPublish()
	}
}

func (r *runner) onClosed() {
	r.closing = nil
	if r.st == publishing && r.published == nil {
		r.startPublish()
	}
}

// unpublish closes the page and the tunnel; a later prompt publishes a new page with a new URL.
func (r *runner) unpublish() {
	if r.st != running || !r.listening {
		return
	}
	log.Print(msg.T("run.unpublished", r.cfg.UnpublishAfter))
	r.tunExited = nil // stopping it is not a failure
	old, oldTun, ch := r.sess, r.tun, make(chan struct{})
	grace, verbose := r.cfg.CloseGrace, r.cfg.Verbose // the goroutine must not read the runner's fields
	old.Unpublish()
	go func() {
		old.Close(grace)
		if oldTun != nil {
			oldTun.Stop()
			if verbose {
				log.Print(msg.T("run.tunnel_stopped"))
			}
		}
		close(ch)
	}()
	r.closing, r.listening, r.tun = ch, false, nil
	r.sess = r.newSession()
	r.answers = r.sess.Answers()
}

func (r *runner) onPublished(res publishResult) {
	r.published = nil
	r.tun = res.tun
	if res.err != nil {
		if !r.stopped { // otherwise the error is only our cancel
			log.Print(msg.T("run.stop.publish", res.err))
			r.logTunnel(r.tun)
			r.stop("publish_failed")
		}
		return
	}
	r.listening = true
	if r.tun != nil {
		r.tunExited = r.tun.Exited()
		if r.cfg.Verbose {
			log.Print(msg.T("run.tunnel_started"))
		}
	}
	if r.st != publishing {
		return
	}
	if r.echoTurnedOn() { // the command gave up while the page was being published
		log.Print(msg.T("run.withdrawn", r.prompt))
		r.setState(running)
		r.startIdle()
		return
	}
	r.ask()
}

// onAnswer writes an answer to the command. The receiver owns v and zeroes it.
func (r *runner) onAnswer(v []byte) {
	if r.st != waiting {
		clear(v)
		return
	}
	if r.echoTurnedOn() { // checked again just before writing: the value would be shown, or read as something else
		clear(v)
		log.Print(msg.T("run.answer_dropped", r.prompt))
		r.withdraw()
		return
	}
	b := append(append(make([]byte, 0, len(v)+1), v...), '\r')
	if _, err := r.master.Write(b); err != nil {
		log.Print(msg.T("run.write_failed", err)) // the error never holds the value
	}
	clear(b)
	if r.echo {
		r.filter.Expect(v) // zeroes v once the echo is removed
	} else {
		clear(v)
	}
	if r.cfg.Verbose {
		log.Print(msg.T("run.answered"))
	}
	r.tail = r.tail[:0]
	r.deadline.Stop()
	r.deadlineC = nil
	r.setState(running)
	r.startIdle()
}

// startIdle starts the unpublish_after timer.
func (r *runner) startIdle() {
	if r.cfg.UnpublishAfter > 0 {
		r.idle.Reset(r.cfg.UnpublishAfter)
		r.idleC = r.idle.C
	}
}

func (r *runner) onSignal(sig syscall.Signal) {
	r.sigCount++
	if r.sigCount > 1 {
		r.killCommand()
		return
	}
	r.firstSig = sig
	log.Print(msg.T("run.stop.signal", unix.SignalName(sig)))
	r.stop("signal")
}

// drain reads what is left after the command exited. A child the command left behind
// may keep the PTY open, so it gives up after a while.
func (r *runner) drain() {
	timeout := time.After(drainAfterExit)
	for r.chunks != nil {
		select {
		case c, ok := <-r.chunks:
			if ok {
				r.output(c)
			} else {
				r.chunks = nil
			}
		case <-timeout:
			r.chunks = nil
		}
	}
}

// finish cleans up in order: page, HTTP, cloudflared, then the done notification.
func (r *runner) finish() int {
	if r.closing != nil { // an unpublished page is still stopping: it must be gone before done
		<-r.closing
	}
	r.output(r.filter.Flush()) // what was held back for a value that never came back

	code := exitCode(r.cmd.ProcessState)
	switch r.reason {
	case "timeout", "max_repeats", "max_inputs", "publish_failed":
		code = codeStopped
	case "signal":
		code = 128 + int(r.firstSig)
	}

	if r.published != nil { // still publishing: cancel and take what was started
		r.cancel()
		r.tun = (<-r.published).tun
	}
	r.sess.Finish(code, r.reason)
	r.sess.Close(r.cfg.CloseGrace)
	if r.tun != nil {
		r.tun.Stop()
		if r.cfg.Verbose {
			log.Print(msg.T("run.tunnel_stopped"))
		}
	}
	return r.done(code, r.reason)
}

func (r *runner) done(code int, reason string) int {
	r.notifier.Send("done", map[string]any{"code": code, "reason": reason})
	r.notifier.Close()
	return code
}

func (r *runner) newSession() *web.Session {
	s := web.New(r.cfg.Label, r.host)
	if r.cfg.Verbose {
		s.Log = func(method, endpoint string, status int) { log.Print(msg.T("run.http", method, endpoint, status)) }
	}
	return s
}

func (r *runner) setState(s state) {
	r.st = s
	if r.cfg.Verbose {
		log.Print(msg.T("run.state", stateNames[s]))
	}
}

// stop ends the command with SIGTERM (SIGKILL after killAfter). The first reason is kept.
func (r *runner) stop(reason string) {
	if r.stopped {
		return
	}
	r.stopped, r.reason = true, reason
	r.cancel()
	if r.deadline != nil {
		r.deadline.Stop()
		r.deadlineC = nil
	}
	signalGroup(r.cmd, r.exited, syscall.SIGTERM)
	r.killC = time.After(killAfter)
	r.setState(stopping)
}

func (r *runner) killCommand() {
	log.Print(msg.T("run.kill"))
	signalGroup(r.cmd, r.exited, syscall.SIGKILL)
}

// ask shows the prompt on the page and notifies.
func (r *runner) ask() {
	d := time.Now().Add(r.cfg.InputTimeout)
	r.sess.Ask(r.prompt, !r.echo, r.prompts.count, d)
	r.deadline = time.NewTimer(r.cfg.InputTimeout)
	r.deadlineC = r.deadline.C
	r.setState(waiting)
	log.Print(msg.T("run.waiting", r.cfg.Label, r.prompt))
	if r.notifier == nil {
		log.Print(msg.T("run.url", r.sess.URL()))
	}
	r.notifier.Send("prompt", map[string]any{"prompt": r.prompt, "count": r.prompts.count, "secret": !r.echo,
		"url": r.sess.URL(), "expires_at": d.Format(time.RFC3339)})
}

func (r *runner) startPublish() {
	r.setState(publishing)
	ch := make(chan publishResult, 1) // the goroutine must not read the runner's fields
	r.published = ch
	ctx, cfg, s, tokenFile := r.ctx, r.cfg, r.sess, r.tokenFile
	go func() { ch <- publish(ctx, cfg, s, tokenFile) }()
}

func (r *runner) stopIdle() {
	r.idle.Stop()
	r.idleC = nil
}

func (r *runner) output(c []byte) {
	c = r.filter.Feed(c)
	if !r.cfg.NoOutput {
		if _, err := os.Stdout.Write(c); err != nil {
			r.cfg.NoOutput = true // stdout is gone (a closed pipe): the command goes on
			log.Print(msg.T("run.stdout_failed", err))
		}
	}
	r.tail = keepTail(r.tail, c)
}

func (r *runner) logTunnel(t *tunnel.Tunnel) {
	u := r.sess.URL()
	for _, l := range t.LastLog() {
		if u != "" { // cloudflared's request errors carry the URL (dest=...), which must not reach the log
			l = strings.ReplaceAll(l, path.Base(u), "<token>")
		}
		log.Print(msg.T("run.cloudflared_log", l))
	}
}

// promptCounter counts detected prompts by the text of their last line.
type promptCounter struct {
	last  string
	count int // times the same prompt came in a row (max_repeats)
	kinds int // prompts that differed from the one before (max_inputs)
}

func (c *promptCounter) see(p string) {
	if p == c.last {
		c.count++
		return
	}
	c.last, c.count = p, 1
	c.kinds++
}

// publish makes the page reachable: Access keys, then listening, then the tunnel.
func publish(ctx context.Context, cfg config.Config, sess *web.Session, tokenFile string) publishResult {
	if cfg.Publish != "cloudflared" {
		return publishResult{err: sess.Listen(cfg.Bind, cfg.Port, cfg.PublicURL, nil)}
	}
	v := access.New(cfg.Access.TeamDomain, cfg.Access.Aud, cfg.Access.Emails)
	if err := v.Fetch(ctx); err != nil {
		return publishResult{err: err}
	}
	verify := v.Verify
	if cfg.Verbose {
		verify = func(r *http.Request) error {
			err := v.Verify(r)
			if err != nil {
				log.Print(msg.T("run.verify_failed", err))
			}
			return err
		}
	}
	if err := sess.Listen(cfg.Bind, cfg.Port, cfg.PublicURL, verify); err != nil {
		return publishResult{err: err}
	}
	t, err := tunnel.Start(ctx, cfg.Cloudflared, tokenFile, cfg.PublishTimeout)
	return publishResult{tun: t, err: err}
}

// signalGroup sends sig to the command's process group (it is a session leader, so the group id is its pid),
// so that a wrapper script and the programs it started are stopped together.
// Once the command has been reaped its pid may be reused, so then nothing is sent.
func signalGroup(cmd *exec.Cmd, exited <-chan struct{}, sig syscall.Signal) {
	select {
	case <-exited:
	default:
		unix.Kill(-cmd.Process.Pid, sig)
	}
}

// exitCode is the command's exit code, or 128+N if it was killed by signal N.
func exitCode(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

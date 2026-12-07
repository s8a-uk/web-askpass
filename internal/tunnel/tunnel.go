// Package tunnel starts, watches and stops cloudflared.
package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

const (
	keepLines    = 20
	pollInterval = 300 * time.Millisecond
	pollTimeout  = 2 * time.Second
	stopTimeout  = 10 * time.Second
)

// Tunnel is a running cloudflared.
type Tunnel struct {
	cmd      *exec.Cmd
	logs     *lineBuf
	exited   chan struct{} // closed when cloudflared exits before Stop
	done     chan struct{} // closed when cloudflared exits
	waitErr  error         // set before done is closed
	stopping atomic.Bool
	stopOnce sync.Once
}

// Check is the start-up check: cloudflared is found, and the token file is private,
// or, when it does not exist, TUNNEL_TOKEN is set.
func Check(cloudflared, tokenFile string) error {
	if _, err := exec.LookPath(cloudflared); err != nil { // LookPath also checks that it is executable
		return errors.New(msg.T("tunnel.not_found", err))
	}
	fi, err := os.Stat(tokenFile)
	if errors.Is(err, os.ErrNotExist) {
		if os.Getenv("TUNNEL_TOKEN") == "" {
			return errors.New(msg.T("tunnel.no_token", tokenFile))
		}
		return nil
	}
	if err != nil {
		return errors.New(msg.T("tunnel.token_stat", tokenFile, err))
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return errors.New(msg.T("tunnel.token_perm", tokenFile))
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return errors.New(msg.T("tunnel.token_perm", tokenFile))
	}
	return nil
}

// readyClient does not follow redirects: /ready is on our own loopback port, never elsewhere.
var readyClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Start runs cloudflared and waits until its /ready returns 200.
// Pass the token file path; if the file does not exist, TUNNEL_TOKEN is passed on instead.
// On failure cloudflared is stopped and the returned *Tunnel (nil if cloudflared never started)
// still gives LastLog; LastLog and Stop are safe on a nil *Tunnel.
func Start(ctx context.Context, cloudflared, tokenFile string, timeout time.Duration) (*Tunnel, error) {
	if err := ctx.Err(); err != nil { // canceled while the earlier steps ran: do not start cloudflared at all
		return nil, errors.New(msg.T("tunnel.canceled", err))
	}
	// shortcut: the port can be taken between Close and cloudflared's bind; that only fails the publish.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, errors.New(msg.T("tunnel.metrics_port", err))
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	metrics := "127.0.0.1:" + strconv.Itoa(port)

	args := []string{"tunnel", "--no-autoupdate", "--loglevel", "warn", "--metrics", metrics, "run"}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if _, err := os.Stat(tokenFile); err == nil {
		args = append(args, "--token-file", tokenFile)
	} else if tok, ok := os.LookupEnv("TUNNEL_TOKEN"); ok {
		env = append(env, "TUNNEL_TOKEN="+tok)
	}

	t := &Tunnel{logs: &lineBuf{}, exited: make(chan struct{}), done: make(chan struct{})}
	t.cmd = exec.Command(cloudflared, args...)
	t.cmd.Env = env
	t.cmd.Stdout = t.logs // same writer for both: exec calls Write from one goroutine at a time
	t.cmd.Stderr = t.logs
	t.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	t.cmd.WaitDelay = time.Second // a child that keeps the log pipes open must not block Wait

	// Pdeathsig fires when the thread that forked exits, so that thread stays locked
	// and alive in this goroutine until cloudflared has exited.
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := t.cmd.Start(); err != nil {
			started <- err
			return // the locked thread is discarded; there is no child
		}
		started <- nil
		t.waitErr = t.cmd.Wait()
		if !t.stopping.Load() {
			close(t.exited)
		}
		close(t.done)
		runtime.UnlockOSThread()
	}()
	if err := <-started; err != nil {
		return nil, errors.New(msg.T("tunnel.start", err))
	}

	if err := t.waitReady(ctx, "http://"+metrics+"/ready", timeout); err != nil {
		t.Stop()
		return t, err
	}
	return t, nil
}

func (t *Tunnel) waitReady(ctx context.Context, url string, timeout time.Duration) error {
	end := time.Now().Add(timeout)
	deadline := time.After(timeout)
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		pctx, cancel := context.WithTimeout(ctx, min(pollTimeout, time.Until(end))) // one poll never outlasts timeout
		req, _ := http.NewRequestWithContext(pctx, http.MethodGet, url, nil)
		if res, err := readyClient.Do(req); err == nil {
			io.Copy(io.Discard, io.LimitReader(res.Body, 4096)) // so the connection is reused
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				cancel()
				return nil
			}
		}
		cancel()
		select {
		case <-t.done:
			return errors.New(msg.T("tunnel.exited", t.waitErr))
		case <-deadline:
			return errors.New(msg.T("tunnel.timeout", timeout))
		case <-ctx.Done():
			return errors.New(msg.T("tunnel.canceled", ctx.Err()))
		case <-tick.C:
		}
	}
}

// Exited is closed when cloudflared exits before Stop.
func (t *Tunnel) Exited() <-chan struct{} { return t.exited }

// Stop sends SIGTERM, waits up to 10 seconds, then SIGKILL. Safe to call more than once.
func (t *Tunnel) Stop() {
	if t == nil {
		return
	}
	t.stopOnce.Do(func() {
		t.stopping.Store(true)
		select {
		case <-t.done:
			return
		default:
		}
		t.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-t.done:
		case <-time.After(stopTimeout):
			t.cmd.Process.Kill()
			<-t.done
		}
	})
}

// LastLog returns the last 20 lines cloudflared wrote to stdout and stderr.
func (t *Tunnel) LastLog() []string {
	if t == nil {
		return nil
	}
	return t.logs.last()
}

// lineBuf keeps the last keepLines lines written to it.
type lineBuf struct {
	mu      sync.Mutex
	lines   []string
	partial string
}

func (b *lineBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.partial + string(p)
	parts := strings.Split(s, "\n")
	b.partial = parts[len(parts)-1]
	b.lines = append(b.lines, parts[:len(parts)-1]...)
	if n := len(b.lines) - keepLines; n > 0 {
		b.lines = append([]string(nil), b.lines[n:]...)
	}
	if len(b.partial) > 4096 { // a line without a newline must not grow without limit
		b.partial = b.partial[len(b.partial)-4096:]
	}
	return len(p), nil
}

func (b *lineBuf) last() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := append([]string(nil), b.lines...)
	if b.partial != "" {
		out = append(out, b.partial)
	}
	if n := len(out) - keepLines; n > 0 {
		out = out[n:]
	}
	return out
}

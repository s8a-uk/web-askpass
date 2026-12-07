// Package notify runs the --notify-cmd with each event as JSON on stdin.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

// hiddenEnv are removed from the command's environment.
var hiddenEnv = []string{"TUNNEL_TOKEN", "TUNNEL_TOKEN_FILE", "CLOUDFLARE_API_TOKEN"}

// Notifier sends events one at a time, in order, from a single goroutine.
type Notifier struct {
	path    string
	timeout time.Duration
	base    map[string]any
	q       chan map[string]any
	done    chan struct{}
}

// New starts the worker. It returns nil when path is empty; a nil Notifier ignores Send and Close.
func New(path string, timeout time.Duration, base map[string]any) *Notifier {
	if path == "" {
		return nil
	}
	n := &Notifier{path: path, timeout: timeout, base: base,
		q: make(chan map[string]any, 64), done: make(chan struct{})}
	go n.run()
	return n
}

// Send queues an event. It never blocks: when the queue is full the event is dropped and logged.
// Do not call it after Close.
func (n *Notifier) Send(event string, fields map[string]any) {
	if n == nil {
		return
	}
	ev := maps.Clone(n.base)
	if ev == nil {
		ev = map[string]any{}
	}
	maps.Copy(ev, fields)
	ev["version"] = 1
	ev["event"] = event
	ev["time"] = time.Now().Format(time.RFC3339)
	select {
	case n.q <- ev:
	default:
		log.Print(msg.T("notify.dropped", event))
	}
}

// Close waits until every queued event has been sent.
func (n *Notifier) Close() {
	if n == nil {
		return
	}
	close(n.q)
	<-n.done
}

func (n *Notifier) run() {
	defer close(n.done)
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(hiddenEnv, name)
	})
	for ev := range n.q {
		n.exec(ev, env)
	}
}

func (n *Notifier) exec(ev map[string]any, env []string) {
	body, err := json.Marshal(ev)
	if err != nil {
		log.Print(msg.T("notify.failed", ev["event"], err))
		return
	}
	defer clear(body) // holds the URL
	ctx, cancel := context.WithTimeout(context.Background(), n.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, n.path) // no arguments, no shell
	// Its own process group, so a timeout also stops what it started (a curl still sending the URL).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return unix.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(body)
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = time.Second // do not hang on children that keep stderr open
	err = cmd.Run()
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		log.Print(msg.T("notify.timeout", n.timeout, ev["event"]))
	case err != nil:
		log.Print(msg.T("notify.failed", ev["event"], err))
	}
}

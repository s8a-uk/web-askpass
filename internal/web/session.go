// Package web serves the input page: one URL per run, bound to one browser.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

type entry struct {
	Prompt  string `json:"prompt"`
	Count   int    `json:"count"`
	Dropped bool   `json:"dropped,omitempty"` // the prompt went away; an answer to it was not written
}

type waiting struct {
	id       string
	prompt   string
	secret   bool
	count    int
	deadline time.Time
}

type done struct {
	Code   int    `json:"code"`
	Reason string `json:"reason"`
}

// Session is the state of the input page for one run of the command.
type Session struct {
	mu       sync.Mutex
	v        int
	changed  chan struct{} // closed and replaced on every change
	label    string
	host     string
	history  []entry
	waiting  *waiting
	done     *done
	closed   bool   // the page is closed while the command keeps running (unpublish_after)
	sid      string // cookie of the bound browser; empty until POST /session
	token    string
	answers  chan []byte
	doneSeen chan struct{} // closed once a state with done or closed reaches the bound browser

	// Log, if set before Listen, is called for every request (for --verbose).
	// endpoint is "page", "session", "state", "input" or "other"; never the path, which holds the token.
	Log func(method, endpoint string, status int)

	url      string
	cookie   string // Set-Cookie attributes after the value
	srv      *http.Server
	seenOnce sync.Once
}

// New makes the token. It does not listen yet.
func New(label, host string) *Session {
	return &Session{
		changed:  make(chan struct{}),
		label:    label,
		host:     host,
		history:  []entry{},
		token:    randString(32),
		answers:  make(chan []byte, 1),
		doneSeen: make(chan struct{}),
	}
}

func randString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Listen starts serving on bind:port. publicURL is the URL prefix the user opens;
// if empty, http://localhost:<port> is used. verify, if not nil, checks every request (403 on error).
func (s *Session) Listen(bind string, port int, publicURL string, verify func(*http.Request) error) error {
	addr := net.JoinHostPort(bind, strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return errors.New(msg.T("tunnel.port_in_use", addr, err))
	}
	if publicURL == "" {
		publicURL = fmt.Sprintf("http://localhost:%d", ln.Addr().(*net.TCPAddr).Port)
	}
	s.url = publicURL + "/" + s.token
	u, err := url.Parse(s.url)
	if err != nil {
		ln.Close()
		return err
	}
	// The cookie path is the path the browser sees, which includes the path of public_url if any.
	s.cookie = "; Path=" + u.EscapedPath() + "; HttpOnly; SameSite=Strict"
	if u.Scheme == "https" {
		s.cookie += "; Secure"
	}
	s.srv = &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           s.handler(verify),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute, // longer than a long poll; without it an idle keep-alive connection stays forever
		MaxHeaderBytes:    16 << 10,
	}
	go s.srv.Serve(ln)
	return nil
}

// URL is the page URL, including the token. Empty before Listen.
func (s *Session) URL() string { return s.url }

// bump records a change and wakes the long polls. Call with mu held.
func (s *Session) bump() {
	s.v++
	close(s.changed)
	s.changed = make(chan struct{})
}

// Ask shows a prompt and waits for an answer on Answers.
// count > 1 means the same prompt again: the last history entry is updated instead of adding one.
func (s *Session) Ask(prompt string, secret bool, count int, deadline time.Time) {
	b := make([]byte, 8)
	rand.Read(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	if count > 1 && len(s.history) > 0 {
		s.history[len(s.history)-1].Count = count
	} else {
		s.history = append(s.history, entry{Prompt: prompt, Count: count}) // count > 1 here after a reopen
	}
	s.waiting = &waiting{id: hex.EncodeToString(b), prompt: prompt, secret: secret, count: count, deadline: deadline}
	s.bump()
}

// Answers delivers accepted values. The receiver owns the slice and should zero it after use.
func (s *Session) Answers() <-chan []byte { return s.answers }

// answer accepts value for the request id. It reports false if that request is not waiting.
func (s *Session) answer(id string, value []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	// After the deadline the run loop drops the value, so do not tell the page it was accepted.
	if s.waiting == nil || subtle.ConstantTimeCompare([]byte(id), []byte(s.waiting.id)) != 1 || !time.Now().Before(s.waiting.deadline) {
		return false
	}
	select {
	case s.answers <- value:
	default: // the previous answer is still unread; Ask is not called before it is read
		return false
	}
	s.waiting = nil
	s.bump()
	return true
}

// Withdraw takes back the prompt being asked, or the answer just accepted, because the command moved on.
// The last history entry is marked as not answered.
func (s *Session) Withdraw() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting = nil
	s.dropUnread()
	if len(s.history) > 0 {
		s.history[len(s.history)-1].Dropped = true
	}
	s.bump()
}

// dropUnread zeroes an accepted answer that nobody will read. Call with mu held, from the receiver's goroutine.
func (s *Session) dropUnread() {
	select {
	case v := <-s.answers:
		clear(v)
	default:
	}
}

// Finish tells the page that the command ended.
func (s *Session) Finish(code int, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting = nil
	s.dropUnread()
	s.done = &done{Code: code, Reason: reason}
	s.bump()
}

// Unpublish tells the page that input is closed while the command keeps running. Call Close after it.
func (s *Session) Unpublish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting = nil
	s.dropUnread()
	s.closed = true
	s.bump()
}

// Close waits up to grace for the end to reach the bound browser, then stops the server.
// It does nothing if Listen was not called.
func (s *Session) Close(grace time.Duration) {
	if s.srv == nil {
		return
	}
	s.mu.Lock()
	bound := s.sid != ""
	s.mu.Unlock()
	if bound {
		select {
		case <-s.doneSeen:
		case <-time.After(grace):
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s.srv.Shutdown(ctx) != nil {
		s.srv.Close()
	}
}

// bind binds the browser on the first call. It returns the new cookie value ("" if already bound to cookie)
// and whether the request belongs to the bound browser.
func (s *Session) bind(cookie string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sid == "" {
		s.sid = randString(32)
		return s.sid, true
	}
	return "", s.isBound(cookie)
}

func (s *Session) bound(cookie string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isBound(cookie)
}

func (s *Session) isBound(cookie string) bool {
	return s.sid != "" && subtle.ConstantTimeCompare([]byte(cookie), []byte(s.sid)) == 1
}

type stateWaiting struct {
	ID        string `json:"id"`
	Prompt    string `json:"prompt"`
	Secret    bool   `json:"secret"`
	Count     int    `json:"count"`
	ExpiresIn int    `json:"expires_in"`
}

type state struct {
	V       int           `json:"v"`
	Label   string        `json:"label"`
	Host    string        `json:"host"`
	History []entry       `json:"history"`
	Waiting *stateWaiting `json:"waiting"`
	Done    *done         `json:"done"`
	Closed  bool          `json:"closed,omitempty"`
}

// snapshot returns the state if it is newer than since (or the run is over),
// otherwise nil and a channel that is closed on the next change.
func (s *Session) snapshot(since int) (*state, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.v <= since && s.done == nil && !s.closed {
		return nil, s.changed
	}
	st := &state{V: s.v, Label: s.label, Host: s.host, History: slices.Clone(s.history), Done: s.done, Closed: s.closed}
	if w := s.waiting; w != nil {
		st.Waiting = &stateWaiting{ID: w.id, Prompt: w.prompt, Secret: w.secret, Count: w.count,
			ExpiresIn: max(0, int(math.Round(time.Until(w.deadline).Seconds())))}
	}
	return st, nil
}

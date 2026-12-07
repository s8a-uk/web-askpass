package web

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

const (
	maxBody     = 4096
	bodyTimeout = 10 * time.Second
	maxValue    = 1024 // characters
	pollTimeout = 25 * time.Second
)

//go:embed page.html
var pageFS embed.FS

var page = template.Must(template.ParseFS(pageFS, "page.html"))

// statusWriter remembers the status for the access log.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// handler checks, in order: the token (404), verify (403), cross-origin requests (403), then routes.
func (s *Session) handler(verify func(*http.Request) error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{t}", s.servePage)
	mux.HandleFunc("POST /{t}/session", s.serveSession)
	mux.HandleFunc("GET /{t}/state", s.serveState)
	mux.HandleFunc("POST /{t}/input", s.serveInput)
	inner := http.NewCrossOriginProtection().Handler(mux)

	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		h := rw.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		w := &statusWriter{ResponseWriter: rw}
		seg, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		ok := subtle.ConstantTimeCompare([]byte(seg), []byte(s.token)) == 1
		if s.Log != nil {
			defer func() {
				ep := "other"
				if ok {
					ep = endpoint(rest)
				}
				s.Log(r.Method, ep, w.status)
			}()
		}
		switch {
		case !ok:
			http.Error(w, "not found", http.StatusNotFound)
		case verify != nil && verify(r) != nil:
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			inner.ServeHTTP(w, r)
		}
	})
}

func endpoint(rest string) string {
	switch rest {
	case "":
		return "page"
	case "session", "state", "input":
		return rest
	}
	return "other"
}

func (s *Session) servePage(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 16)
	rand.Read(b)
	nonce := base64.RawURLEncoding.EncodeToString(b)
	text := msg.Page()
	var buf bytes.Buffer
	if err := page.Execute(&buf, map[string]any{"Nonce": nonce, "Lang": text["page.lang"], "Title": text["page.title"], "Text": text}); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+
		"'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}

func sidOf(r *http.Request) string {
	if c, err := r.Cookie("sid"); err == nil {
		return c.Value
	}
	return ""
}

func (s *Session) serveSession(w http.ResponseWriter, r *http.Request) {
	sid, ok := s.bind(sidOf(r))
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if sid != "" {
		w.Header().Set("Set-Cookie", "sid="+sid+s.cookie)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Session) serveState(w http.ResponseWriter, r *http.Request) {
	if !s.bound(sidOf(r)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	since := 0
	if q := r.URL.Query().Get("v"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		since = n
	}
	timer := time.NewTimer(pollTimeout)
	defer timer.Stop()
	for {
		st, changed := s.snapshot(since)
		if st == nil {
			select {
			case <-changed:
				continue
			case <-timer.C:
				st, _ = s.snapshot(-1)
			case <-r.Context().Done():
				return
			}
		}
		body, _ := json.Marshal(st)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Write(body)
		if st.Done != nil || st.Closed {
			s.seenOnce.Do(func() { close(s.doneSeen) })
		}
		return
	}
}

func (s *Session) serveInput(w http.ResponseWriter, r *http.Request) {
	if !s.bound(sidOf(r)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	// The server has no ReadTimeout (long polls), so a body sent very slowly must not hold the handler.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyTimeout))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	defer clear(body)
	if err != nil || len(body) == 0 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var req struct {
		ID    string  `json:"id"`
		Value *string `json:"value"`
	}
	// shortcut: the decoded string cannot be zeroed and stays until GC; use runtime/secret once it is stable.
	if json.Unmarshal(body, &req) != nil || req.Value == nil || !validValue(*req.Value) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	value := []byte(*req.Value)
	if !s.answer(req.ID, value) {
		clear(value)
		http.Error(w, "conflict", http.StatusConflict)
		return
	}
	io.WriteString(w, "ok")
}

// validValue allows up to maxValue characters and no control characters (U+0000-U+001F, U+007F-U+009F).
func validValue(v string) bool {
	if utf8.RuneCountInString(v) > maxValue {
		return false
	}
	for _, c := range v {
		if c < 0x20 || (c >= 0x7f && c <= 0x9f) {
			return false
		}
	}
	return true
}

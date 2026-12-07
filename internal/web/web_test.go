package web

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func start(t *testing.T, publicURL string, verify func(*http.Request) error) (*Session, string) {
	t.Helper()
	s := New("backup", "nas")
	if err := s.Listen("127.0.0.1", 0, publicURL, verify); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(0) })
	base := s.URL()
	if publicURL != "" { // reach the server directly; URL() is what the user sees
		base = "http://" + s.srv.Addr + "/" + s.token
	}
	return s, base
}

type resp struct {
	status int
	header http.Header
	body   string
}

func do(t *testing.T, method, url, sid, ctype, body string, hdr ...string) resp {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: "sid", Value: sid})
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return resp{r.StatusCode, r.Header, string(b)}
}

func bindSID(t *testing.T, base string) string {
	t.Helper()
	r := do(t, "POST", base+"/session", "", "", "")
	if r.status != 204 {
		t.Fatalf("POST /session = %d", r.status)
	}
	for _, c := range (&http.Response{Header: r.header}).Cookies() {
		if c.Name == "sid" {
			return c.Value
		}
	}
	t.Fatal("no sid cookie")
	return ""
}

func getState(t *testing.T, base, sid string, v int) state {
	t.Helper()
	r := do(t, "GET", base+"/state?v="+strconv.Itoa(v), sid, "", "")
	if r.status != 200 {
		t.Fatalf("state = %d", r.status)
	}
	var st state
	if err := json.Unmarshal([]byte(r.body), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestBinding(t *testing.T) {
	s, base := start(t, "", nil)
	if !strings.HasPrefix(s.URL(), "http://localhost:") {
		t.Errorf("URL = %q", s.URL())
	}
	// GET (a link preview) does not bind and sets no cookie.
	for range 2 {
		r := do(t, "GET", base, "", "", "")
		if r.status != 200 || r.header.Get("Set-Cookie") != "" {
			t.Fatalf("GET page = %d, Set-Cookie %q", r.status, r.header.Get("Set-Cookie"))
		}
	}
	if r := do(t, "GET", base+"/state", "", "", ""); r.status != 403 {
		t.Errorf("state without cookie = %d", r.status)
	}
	r := do(t, "POST", base+"/session", "", "", "")
	sc := r.header.Get("Set-Cookie")
	if r.status != 204 || !strings.HasPrefix(sc, "sid=") || !strings.HasSuffix(sc, "; Path=/"+s.token+"; HttpOnly; SameSite=Strict") {
		t.Fatalf("first POST /session = %d, Set-Cookie %q", r.status, sc)
	}
	sid := strings.TrimPrefix(strings.Split(sc, ";")[0], "sid=")
	if r := do(t, "POST", base+"/session", sid, "", ""); r.status != 204 || r.header.Get("Set-Cookie") != "" {
		t.Errorf("reload POST /session = %d, Set-Cookie %q", r.status, r.header.Get("Set-Cookie"))
	}
	// A second browser.
	for _, c := range []string{"", other(sid)} {
		if r := do(t, "POST", base+"/session", c, "", ""); r.status != 403 {
			t.Errorf("second browser POST /session (cookie %q) = %d", c, r.status)
		}
		if r := do(t, "GET", base+"/state", c, "", ""); r.status != 403 {
			t.Errorf("second browser state = %d", r.status)
		}
		if r := do(t, "POST", base+"/input", c, "application/json", `{"id":"x","value":"y"}`); r.status != 403 {
			t.Errorf("second browser input = %d", r.status)
		}
	}
	host := strings.TrimSuffix(base, "/"+s.token)
	for _, u := range []string{host + "/", host + "/" + other(s.token), host + "/" + other(s.token) + "/session", host + "/" + s.token + "x"} {
		if r := do(t, "POST", u, sid, "", ""); r.status != 404 {
			t.Errorf("POST %s = %d", u, r.status)
		}
		if r := do(t, "GET", u, sid, "", ""); r.status != 404 {
			t.Errorf("GET %s = %d", u, r.status)
		}
	}
	if r := do(t, "GET", base+"/other", sid, "", ""); r.status != 404 {
		t.Errorf("unknown path = %d", r.status)
	}
	if r := do(t, "GET", base+"/input", sid, "", ""); r.status != 405 {
		t.Errorf("GET /input = %d", r.status)
	}
}

func TestCookieAttributes(t *testing.T) {
	s, base := start(t, "https://ask.example.com", nil)
	if s.URL() != "https://ask.example.com/"+s.token {
		t.Errorf("URL = %q", s.URL())
	}
	if sc := do(t, "POST", base+"/session", "", "", "").header.Get("Set-Cookie"); !strings.HasSuffix(sc, "; Path=/"+s.token+"; HttpOnly; SameSite=Strict; Secure") {
		t.Errorf("Set-Cookie = %q", sc)
	}
	s, base = start(t, "http://example.com:8080/askpw", nil)
	if sc := do(t, "POST", base+"/session", "", "", "").header.Get("Set-Cookie"); !strings.HasSuffix(sc, "; Path=/askpw/"+s.token+"; HttpOnly; SameSite=Strict") {
		t.Errorf("Set-Cookie with a path = %q", sc)
	}
}

func TestHeaders(t *testing.T) {
	s, base := start(t, "", nil)
	sid := bindSID(t, base)
	host := strings.TrimSuffix(base, "/"+s.token)
	common := map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff"}
	for _, r := range []resp{
		do(t, "GET", base, "", "", ""),
		do(t, "GET", host+"/nope", "", "", ""),
		do(t, "GET", base+"/state?v=0", "", "", ""),
		do(t, "GET", base+"/state?v=-1", sid, "", ""),
		do(t, "POST", base+"/input", sid, "text/plain", "x"),
	} {
		for k, v := range common {
			if r.header.Get(k) != v {
				t.Errorf("status %d: %s = %q", r.status, k, r.header.Get(k))
			}
		}
	}

	nonceRe := regexp.MustCompile(`^default-src 'none'; script-src 'nonce-([A-Za-z0-9_-]{22})'; style-src 'nonce-([A-Za-z0-9_-]{22})'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'$`)
	var nonces []string
	for range 2 {
		r := do(t, "GET", base, "", "", "")
		m := nonceRe.FindStringSubmatch(r.header.Get("Content-Security-Policy"))
		if m == nil || m[1] != m[2] {
			t.Fatalf("CSP = %q", r.header.Get("Content-Security-Policy"))
		}
		if !strings.Contains(r.body, `<script nonce="`+m[1]+`">`) || !strings.Contains(r.body, `<style nonce="`+m[1]+`">`) {
			t.Error("page does not use the nonce")
		}
		if r.header.Get("Content-Type") != "text/html; charset=utf-8" || !strings.Contains(r.body, `<html lang="en">`) || !strings.Contains(r.body, `"page.send":"Send"`) {
			t.Errorf("page: %s\n%s", r.header.Get("Content-Type"), r.body)
		}
		nonces = append(nonces, m[1])
	}
	if nonces[0] == nonces[1] {
		t.Error("nonce is reused")
	}
	if r := do(t, "GET", base+"/state?v=-1", sid, "", ""); r.header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("state Content-Type = %q", r.header.Get("Content-Type"))
	}
}

func TestVerify(t *testing.T) {
	allow := false
	s, base := start(t, "", func(r *http.Request) error {
		if allow {
			return nil
		}
		return errors.New("no jwt")
	})
	if r := do(t, "GET", base, "", "", ""); r.status != 403 || r.body != "forbidden\n" {
		t.Errorf("rejected page = %d %q", r.status, r.body)
	}
	if r := do(t, "POST", base+"/session", "", "", ""); r.status != 403 {
		t.Errorf("rejected session = %d", r.status)
	}
	host := strings.TrimSuffix(base, "/"+s.token)
	if r := do(t, "GET", host+"/wrong", "", "", ""); r.status != 404 {
		t.Errorf("wrong token before verify = %d", r.status)
	}
	allow = true
	if r := do(t, "GET", base, "", "", ""); r.status != 200 {
		t.Errorf("accepted page = %d", r.status)
	}
	bindSID(t, base)
}

func TestCrossOrigin(t *testing.T) {
	_, base := start(t, "", nil)
	if r := do(t, "POST", base+"/session", "", "", "", "Sec-Fetch-Site", "cross-site"); r.status != 403 {
		t.Errorf("cross-site POST /session = %d", r.status)
	}
	if r := do(t, "POST", base+"/session", "", "", "", "Sec-Fetch-Site", "same-origin"); r.status != 204 {
		t.Errorf("same-origin POST /session = %d", r.status)
	}
}

func TestInput(t *testing.T) {
	s, base := start(t, "", nil)
	sid := bindSID(t, base)
	post := func(ctype, body string) int { return do(t, "POST", base+"/input", sid, ctype, body).status }

	if c := post("application/json", `{"id":"0000000000000000","value":"x"}`); c != 409 {
		t.Errorf("not waiting = %d", c)
	}
	s.Ask("Password:", true, 1, time.Now().Add(time.Minute))
	id := getState(t, base, sid, 0).Waiting.ID
	ok := func(v string) string { b, _ := json.Marshal(map[string]string{"id": id, "value": v}); return string(b) }
	for _, c := range []struct {
		name, ctype, body string
		want              int
	}{
		{"form", "application/x-www-form-urlencoded", "value=x", 415},
		{"no type", "", ok("x"), 415},
		{"text", "text/plain", ok("x"), 415},
		{"empty", "application/json", "", 400},
		{"too large", "application/json", `{"id":"` + id + `","value":"x","pad":"` + strings.Repeat("a", 4096) + `"}`, 400},
		{"not json", "application/json", "{", 400},
		{"array", "application/json", "[]", 400},
		{"null", "application/json", "null", 400},
		{"no value", "application/json", `{"id":"` + id + `"}`, 400},
		{"number", "application/json", `{"id":"` + id + `","value":1}`, 400},
		{"newline", "application/json", ok("a\nb"), 400},
		{"cr", "application/json", ok("a\r"), 400},
		{"nul", "application/json", ok("a\x00"), 400},
		{"del", "application/json", ok("a\x7f"), 400},
		{"esc", "application/json", ok("\x1b[A"), 400},
		{"c1", "application/json", ok("a\u009b"), 400},
		{"1025", "application/json", ok(strings.Repeat("a", 1025)), 400},
		{"wrong id", "application/json", `{"id":"0000000000000000","value":"x"}`, 409},
		{"no id", "application/json", `{"value":"x"}`, 409},
	} {
		if got := post(c.ctype, c.body); got != c.want {
			t.Errorf("%s = %d, want %d", c.name, got, c.want)
		}
	}
	select {
	case v := <-s.Answers():
		t.Fatalf("unexpected answer %q", v)
	default:
	}

	value := strings.Repeat("あ", 1024) // 1024 characters, 3072 bytes
	if c := post("application/json; charset=utf-8", ok(value)); c != 200 {
		t.Fatalf("valid input = %d", c)
	}
	if got := <-s.Answers(); string(got) != value {
		t.Errorf("answer = %q", got)
	}
	if c := post("application/json", ok("again")); c != 409 {
		t.Errorf("second answer to the same request = %d", c)
	}
	if st := getState(t, base, sid, 0); st.Waiting != nil {
		t.Errorf("still waiting: %+v", st.Waiting)
	}
}

func TestState(t *testing.T) {
	s, base := start(t, "", nil)
	sid := bindSID(t, base)
	if r := do(t, "GET", base+"/state?v=abc", sid, "", ""); r.status != 400 {
		t.Errorf("v=abc = %d", r.status)
	}
	s.Ask("Password:", true, 1, time.Now().Add(100*time.Second))
	st := getState(t, base, sid, 0)
	if st.Label != "backup" || st.Host != "nas" || st.Done != nil || len(st.History) != 1 || st.History[0] != (entry{Prompt: "Password:", Count: 1}) {
		t.Errorf("state = %+v", st)
	}
	w := st.Waiting
	if w == nil || len(w.ID) != 16 || w.Prompt != "Password:" || !w.Secret || w.Count != 1 || w.ExpiresIn < 99 || w.ExpiresIn > 100 {
		t.Errorf("waiting = %+v", w)
	}
	s.Ask("Password:", false, 2, time.Now().Add(time.Minute))
	st2 := getState(t, base, sid, st.V)
	if len(st2.History) != 1 || st2.History[0].Count != 2 || st2.Waiting.Count != 2 || st2.Waiting.Secret || st2.Waiting.ID == w.ID {
		t.Errorf("state after the same prompt = %+v %+v", st2, st2.Waiting)
	}
	s.Ask("PIN:", true, 1, time.Now().Add(-time.Second))
	st3 := getState(t, base, sid, st2.V)
	if len(st3.History) != 2 || st3.Waiting.ExpiresIn != 0 {
		t.Errorf("state after another prompt = %+v %+v", st3, st3.Waiting)
	}
	if c := do(t, "POST", base+"/input", sid, "application/json", `{"id":"`+st3.Waiting.ID+`","value":"x"}`).status; c != 409 {
		t.Errorf("input after the deadline = %d", c)
	}

	s.Finish(124, "timeout")
	r := do(t, "GET", base+"/state?v="+strconv.Itoa(st3.V), sid, "", "")
	if !strings.Contains(r.body, `"waiting":null`) || !strings.Contains(r.body, `"done":{"code":124,"reason":"timeout"}`) {
		t.Errorf("finished state = %s", r.body)
	}
	// After the end, a poll returns at once even if nothing changed.
	var fin state
	json.Unmarshal([]byte(r.body), &fin)
	start := time.Now()
	getState(t, base, sid, fin.V)
	if time.Since(start) > 5*time.Second {
		t.Error("poll after the end waited")
	}
	if c := do(t, "POST", base+"/input", sid, "application/json", `{"id":"`+st3.Waiting.ID+`","value":"x"}`).status; c != 409 {
		t.Errorf("input after the end = %d", c)
	}
}

func TestLongPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New("l", "h")
		sid, _ := s.bind("")
		h := s.handler(nil)
		poll := func(v int) <-chan *httptest.ResponseRecorder {
			ch := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				req := httptest.NewRequest("GET", "/"+s.token+"/state?v="+strconv.Itoa(v), nil)
				req.AddCookie(&http.Cookie{Name: "sid", Value: sid})
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				ch <- rec
			}()
			return ch
		}
		// v older than the state: at once.
		rec := <-poll(-1)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"v":0`) {
			t.Fatalf("first poll: %d %s", rec.Code, rec.Body)
		}
		// A change wakes the poll without waiting.
		ch := poll(0)
		synctest.Wait()
		select {
		case <-ch:
			t.Fatal("poll returned without a change")
		default:
		}
		t0 := time.Now()
		s.Ask("Password:", true, 1, time.Now().Add(time.Minute))
		rec = <-ch
		if time.Since(t0) != 0 || !strings.Contains(rec.Body.String(), `"v":1`) {
			t.Errorf("woken poll after %v: %s", time.Since(t0), rec.Body)
		}
		// No change: returns the same state after 25 seconds.
		ch = poll(1)
		time.Sleep(25*time.Second - time.Nanosecond)
		synctest.Wait()
		select {
		case <-ch:
			t.Fatal("poll returned before 25s")
		default:
		}
		time.Sleep(time.Nanosecond)
		rec = <-ch
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"v":1`) {
			t.Errorf("timed-out poll: %d %s", rec.Code, rec.Body)
		}
	})
}

func TestClose(t *testing.T) {
	// Nobody bound: no grace wait.
	s := New("l", "h")
	if err := s.Listen("127.0.0.1", 0, "", nil); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	s.Finish(0, "exit")
	s.Close(10 * time.Second)
	if time.Since(t0) > 3*time.Second {
		t.Errorf("Close without a browser took %v", time.Since(t0))
	}
	if _, err := http.Get(s.URL()); err == nil {
		t.Error("server still answers after Close")
	}

	// Bound, and the end is never fetched: waits for grace.
	s, base := start(t, "", nil)
	bindSID(t, base)
	s.Finish(0, "exit")
	t0 = time.Now()
	s.Close(300 * time.Millisecond)
	if d := time.Since(t0); d < 300*time.Millisecond || d > 3*time.Second {
		t.Errorf("Close with an unseen end took %v", d)
	}

	// Bound, and the browser fetches the end: returns once it is delivered.
	s, base = start(t, "", nil)
	sid := bindSID(t, base)
	got := make(chan state)
	go func() { got <- getState(t, base, sid, 0) }()
	time.Sleep(100 * time.Millisecond)
	t0 = time.Now()
	s.Finish(3, "signal")
	s.Close(10 * time.Second)
	if d := time.Since(t0); d > 3*time.Second {
		t.Errorf("Close after the end was fetched took %v", d)
	}
	if st := <-got; st.Done == nil || st.Done.Code != 3 || st.Done.Reason != "signal" {
		t.Errorf("delivered state = %+v", st)
	}

	New("l", "h").Close(time.Second) // never listened: no-op
}

func TestListenInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := New("l", "h").Listen("127.0.0.1", ln.Addr().(*net.TCPAddr).Port, "", nil); err == nil {
		t.Error("Listen on a used port succeeded")
	}
}

func TestLog(t *testing.T) {
	s := New("l", "h")
	var lines []string
	s.Log = func(method, endpoint string, status int) {
		lines = append(lines, method+" "+endpoint+" "+strconv.Itoa(status))
	}
	h := s.handler(nil)
	for _, c := range []struct{ method, path string }{
		{"GET", "/" + s.token}, {"POST", "/" + s.token + "/session"}, {"GET", "/" + s.token + "/state?v=-1"},
		{"POST", "/" + s.token + "/input"}, {"GET", "/" + s.token + "/x"}, {"GET", "/nope"},
	} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(c.method, c.path, nil))
	}
	want := "GET page 200|POST session 204|GET state 403|POST input 403|GET other 404|GET other 404"
	if got := strings.Join(lines, "|"); got != want {
		t.Errorf("log = %s, want %s", got, want)
	}
}

// other returns a value of the same length that differs from v in the first byte.
func other(v string) string {
	if v[0] == 'x' {
		return "y" + v[1:]
	}
	return "x" + v[1:]
}

func TestWithdrawZeroesUnreadAnswer(t *testing.T) {
	s := New("backup", "nas")
	s.Ask("Password:", true, 1, time.Now().Add(time.Minute))
	v := []byte("secret")
	if !s.answer(s.waiting.id, v) {
		t.Fatal("answer refused")
	}
	s.Withdraw() // nobody reads Answers
	if string(v) != "\x00\x00\x00\x00\x00\x00" || !s.history[0].Dropped {
		t.Errorf("value %q, history %+v", v, s.history)
	}
}

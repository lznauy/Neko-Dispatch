package obs

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBrowserAuthentication(t *testing.T) {
	s := NewServer(nil, NewLive(), nil, "secret", "", nil)
	h := s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	request := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/", "", nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("homepage: %d", w.Code)
	}
	if w := request("GET", "/login", "", nil); w.Code != 200 {
		t.Fatalf("login: %d", w.Code)
	}
	if w := request("POST", "/login", "token=wrong", nil); w.Code != 401 {
		t.Fatal("wrong token accepted")
	}
	w := request("POST", "/login", url.Values{"token": {"secret"}}.Encode(), nil)
	if w.Code != 303 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login failed: %d", w.Code)
	}
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || strings.Contains(c.Value, "secret") {
		t.Fatalf("unsafe cookie: %+v", c)
	}
	for _, path := range []string{"/", "/app.js", "/api/overview", "/api/stream"} {
		if w := request("GET", path, "", c); w.Code != 204 {
			t.Fatalf("cookie request %s: %d", path, w.Code)
		}
	}
	c.Value += "x"
	if w := request("GET", "/api/stream", "", c); w.Code != 401 {
		t.Fatal("tampered cookie accepted")
	}
	expiry := strconv.FormatInt(time.Now().Add(-time.Second).Unix(), 10)
	c.Value = expiry + "." + s.cookieSignature(expiry)
	if w := request("GET", "/api/stream", "", c); w.Code != 401 {
		t.Fatal("expired cookie accepted")
	}
	for _, header := range []string{"Authorization", "X-Nekocode-Token"} {
		r := httptest.NewRequest("GET", "/api/overview", nil)
		value := "secret"
		if header == "Authorization" {
			value = "Bearer " + value
		}
		r.Header.Set(header, value)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 204 {
			t.Fatal("header authentication failed")
		}
	}
	r := httptest.NewRequest("POST", "/login", strings.NewReader("token=secret"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://evil.example")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin login accepted")
	}
}

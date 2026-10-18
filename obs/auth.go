package obs

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const authCookie = "wecom_obs_session"

func (s *Server) cookieSignature(expiry string) string {
	mac := hmac.New(sha256.New, []byte(s.token))
	mac.Write([]byte("wecom-obs-session:" + expiry))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validCookie(r *http.Request) bool {
	c, err := r.Cookie(authCookie)
	if err != nil {
		return false
	}
	expiry, signature, ok := strings.Cut(c.Value, ".")
	ts, err := strconv.ParseInt(expiry, 10, 64)
	return ok && err == nil && ts > time.Now().Unix() && hmac.Equal([]byte(signature), []byte(s.cookieSignature(expiry)))
}

func (s *Server) auth(next http.Handler) http.Handler {
	if s.token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			s.login(w, r)
			return
		}
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(header), "bearer ") {
			header = strings.TrimSpace(header[len("bearer "):])
		} else {
			header = strings.TrimSpace(r.Header.Get("X-Nekocode-Token"))
		}
		if subtle.ConstantTimeCompare([]byte(header), []byte(s.token)) == 1 || s.validCookie(r) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "/index.html") {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="wecom-bot"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'")
	if r.Method == http.MethodPost {
		// Reject cross-origin form submissions; the login page never needs them.
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host && origin != "https://"+r.Host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if r.ParseForm() != nil || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("token")), []byte(s.token)) != 1 {
			http.Error(w, "token 无效", http.StatusUnauthorized)
			return
		}
		expiry := strconv.FormatInt(time.Now().Add(12*time.Hour).Unix(), 10)
		http.SetCookie(w, &http.Cookie{Name: authCookie, Value: expiry + "." + s.cookieSignature(expiry), Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: 12 * 60 * 60})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>观测面板登录</title><h1>观测面板</h1><form method="post" action="/login"><label>访问 Token <input type="password" name="token" autocomplete="current-password" required autofocus></label><button type="submit">登录</button></form></html>`)
}

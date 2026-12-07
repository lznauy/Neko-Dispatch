package obs

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"html/template"
	"net"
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

//go:embed login.html
var loginFS embed.FS

var loginPage = template.Must(template.ParseFS(loginFS, "login.html"))

// IsLoopbackListener reports whether local-only dashboard administration may be enabled.
func IsLoopbackListener(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && loopbackHost(host)
}

func loopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func localDashboardRequest(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(peer).IsLoopback() {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return loopbackHost(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
}

func (s *Server) managementAccess() bool { return s.token != "" || s.localOnly }

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" {
			if s.localOnly && !localDashboardRequest(r) {
				http.Error(w, "local dashboard only", http.StatusForbidden)
				return
			}
			if r.URL.Path == "/login" {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/login" {
			if r.Method == http.MethodGet && s.validCookie(r) {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			s.login(w, r)
			return
		}
		if r.URL.Path == "/healthz" || (r.Method == http.MethodGet && r.URL.Path == "/style.css" && s.assets != nil) {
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
		w.Header().Set("WWW-Authenticate", `Bearer realm="nekodispatch"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	if r.Method == http.MethodPost {
		// Reject cross-origin form submissions; the login page never needs them.
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host && origin != "https://"+r.Host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if r.ParseForm() != nil || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("token")), []byte(s.token)) != 1 {
			renderLogin(w, r, http.StatusUnauthorized)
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
	renderLogin(w, r, http.StatusOK)
}

// The sign-in form uses server-rendered labels so language selection also works
// before authentication, with the login page's script-free content policy.
func renderLogin(w http.ResponseWriter, r *http.Request, status int) {
	const preference = "nekodispatch_locale"
	locale := "en"
	if saved, err := r.Cookie(preference); err == nil && saved.Value == "zh-CN" {
		locale = saved.Value
	}
	if requested := r.URL.Query().Get("lang"); requested == "en" || requested == "zh-CN" {
		locale = requested
		http.SetCookie(w, &http.Cookie{Name: preference, Value: locale, Path: "/", MaxAge: 365 * 24 * 60 * 60, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = loginPage.Execute(w, struct {
		Chinese bool
		Invalid bool
	}{Chinese: locale == "zh-CN", Invalid: status == http.StatusUnauthorized})
}

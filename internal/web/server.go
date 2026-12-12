// Package web serves the HTML5 KVM viewer: an MJPEG frame stream plus JSON
// input endpoints.
package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"jnlp2html5/internal/core"
)

//go:embed index.html
var indexHTML []byte

// Input is the sink for user input translated to KVM HID reports.
type Input interface {
	Keyboard(modifiers byte, keys []byte) error
	MouseRelative(buttons byte, dx, dy, wheel int8) error
	MouseAbsolute(buttons byte, fx, fy float64, wheel int8) error
	SetMouseMode(mode byte) error
	Refresh() error
	PowerStatus() (int, error)
	PowerControl(cmd byte) error
}

// MediaStatus describes a mounted virtual-media image.
type MediaStatus = core.MediaStatus

// Media manages virtual-media (CD-ROM / hard disk / floppy) images.
type Media interface {
	Mount(kind, path string, readOnly bool) error
	Eject(kind string) error
	Status() []MediaStatus
}

// SessionStatus describes the live KVM session, if any.
type SessionStatus struct {
	Connected bool   `json:"connected"`
	Host      string `json:"host,omitempty"`
	Error     string `json:"error,omitempty"`
}

// SessionManager connects/disconnects the live KVM session from an
// uploaded JNLP descriptor.
type SessionManager interface {
	ConnectJNLP(data []byte) error
	// ConnectToken connects using a bare session token (webcookie) for a BMC
	// host, without a JNLP descriptor — the fallback for tokens that are not
	// BMC web-session cookies usable to fetch a fresh JNLP.
	ConnectToken(host, token string) error
	Disconnect() error
	SessionStatus() SessionStatus
	// SetWebSession retains the board web session from a successful
	// board login so a dropped KVM connection can be re-established
	// automatically with a freshly fetched JNLP (no password retained).
	SetWebSession(login core.WebLogin, cookie string)
}

// Server is the HTTP front end.
type Server struct {
	hub   *Hub
	in    Input
	media Media
	mux   *http.ServeMux

	version   string
	startTime time.Time

	sessionMgr SessionManager

	// When bmc is set, logins are forwarded to the board (via the
	// board's core.WebLogin) instead of checking local credentials.
	bmc core.WebLogin

	// webLoginFactory builds a board web-login client for an arbitrary
	// host (session-token sign-in); set from the board driver.
	webLoginFactory func(host string) core.WebLogin

	// Optional username/password authentication (see EnableAuth).
	authEnabled  bool
	authUser     string
	authPassHash [32]byte

	sessionsMu sync.Mutex
	sessions   map[string]webSession // token -> session

	failsMu sync.Mutex
	fails   map[string][]time.Time // remote IP -> recent failed logins
}

// New builds a Server. media may be nil (no media endpoints registered).
func New(hub *Hub, in Input, media Media) *Server {
	s := &Server{hub: hub, in: in, media: media, mux: http.NewServeMux(), version: "dev", startTime: time.Now()}
	s.mux.HandleFunc("/", s.handleIndex)
	s.mux.HandleFunc("/stream.mjpg", s.handleStream)
	s.mux.HandleFunc("/api/info", s.handleInfo)
	s.mux.HandleFunc("/api/key", s.handleKey)
	s.mux.HandleFunc("/api/mouse/rel", s.handleMouseRel)
	s.mux.HandleFunc("/api/mouse/abs", s.handleMouseAbs)
	s.mux.HandleFunc("/api/mouse/mode", s.handleMouseMode)
	s.mux.HandleFunc("/api/power/status", s.handlePowerStatus)
	s.mux.HandleFunc("/api/power/control", s.handlePowerControl)
	s.mux.HandleFunc("/api/session/connect", s.handleSessionConnect)
	s.mux.HandleFunc("/api/session/disconnect", s.handleSessionDisconnect)
	s.mux.HandleFunc("/api/session/status", s.handleSessionStatus)
	s.mux.HandleFunc("/login", s.handleLogin)
	s.mux.HandleFunc("/login/jnlp", s.handleLoginJNLP)
	s.mux.HandleFunc("/login/token", s.handleLoginToken)
	s.mux.HandleFunc("/logout", s.handleLogout)
	s.mux.HandleFunc("/api/refresh", s.handleRefresh)
	if media != nil {
		s.mux.HandleFunc("/api/media/mount", s.handleMediaMount)
		s.mux.HandleFunc("/api/media/eject", s.handleMediaEject)
		s.mux.HandleFunc("/api/media/status", s.handleMediaStatus)
	}
	return s
}

// Handler returns the root HTTP handler, wrapped with the authentication
// middleware when EnableAuth configured credentials.
func (s *Server) Handler() http.Handler {
	h := http.Handler(s.mux)
	if s.authEnabled {
		h = s.withAuth(h)
	}
	return s.withSecurityHeaders(h)
}

// withSecurityHeaders adds conservative response headers for a
// network-exposed console; API and login responses are never cached.
func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "no-referrer")
		if r.URL.Path == "/login" || strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// SetVersion sets the version string reported by /api/info.
func (s *Server) SetVersion(v string) { s.version = v }

// handleInfo reports build and runtime information for health checks
// and debugging.
func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "get only", http.StatusMethodNotAllowed)
		return
	}
	info := map[string]any{
		"version":         s.version,
		"uptimeSeconds":   int64(time.Since(s.startTime).Seconds()),
		"bmcAuth":         s.bmc != nil,
		"authEnabled":     s.authEnabled,
		"streamClients":   0,
		"framesPublished": uint64(0),
	}
	if s.hub != nil {
		info["streamClients"] = s.hub.Subscribers()
		info["framesPublished"] = s.hub.Seq()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(info)
}

// SetSessionManager enables the /api/session/* endpoints.
func (s *Server) SetSessionManager(m SessionManager) { s.sessionMgr = m }

// webSession is a login session issued by this server; in BMC mode it also
// carries the BMC web-session cookie so logout can end that session too.
type webSession struct {
	exp       time.Time
	bmcCookie string
	csrf      string
}

// EnableBMCAuth turns on login by forwarding credentials to the board
// (see core.WebLogin). A successful login also fetches a fresh JNLP
// descriptor and connects the KVM session through the SessionManager,
// if one is set. factory, if non-nil, builds login clients for
// arbitrary hosts (session-token sign-in).
func (s *Server) EnableBMCAuth(bmc core.WebLogin, factory func(host string) core.WebLogin) {
	if bmc == nil {
		return
	}
	s.bmc = bmc
	if factory != nil {
		s.webLoginFactory = factory
	}
	s.authEnabled = true
	s.sessions = make(map[string]webSession)
	s.fails = make(map[string][]time.Time)
}

// SetWebLoginFactory installs the factory used to build board login
// clients for arbitrary hosts in session-token sign-in (when BMC login
// forwarding itself is not enabled).
func (s *Server) SetWebLoginFactory(factory func(host string) core.WebLogin) {
	s.webLoginFactory = factory
}

// EnableAuth turns on username/password login. Passwords are only ever
// kept as SHA-256 digests; successful logins get an HttpOnly session cookie.
func (s *Server) EnableAuth(user, pass string) {
	if user == "" || pass == "" {
		return
	}
	s.authUser = user
	s.authPassHash = sha256.Sum256([]byte(pass))
	s.authEnabled = true
	s.sessions = make(map[string]webSession)
	s.fails = make(map[string][]time.Time)
}

const sessionCookie = "jviewer_session"

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" || strings.HasPrefix(r.URL.Path, "/login/") || r.URL.Path == "/logout" {
			next.ServeHTTP(w, r)
			return
		}
		if s.validSession(r) {
			if r.Method == http.MethodPost && r.Header.Get("Origin") != "" {
				if u, err := url.Parse(r.Header.Get("Origin")); err == nil && u.Host != r.Host {
					http.Error(w, "bad origin", http.StatusForbidden)
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	})
}

func (s *Server) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	sess, ok := s.sessions[c.Value]
	if !ok {
		return false
	}
	if time.Now().After(sess.exp) {
		delete(s.sessions, c.Value)
		return false
	}
	return true
}

func (s *Server) newSession(w http.ResponseWriter, r *http.Request) {
	s.newSessionBMC(w, r, "", "")
}

func (s *Server) newSessionBMC(w http.ResponseWriter, r *http.Request, bmcCookie, csrf string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return
	}
	tok := hex.EncodeToString(b)
	s.sessionsMu.Lock()
	if s.sessions == nil {
		s.sessions = make(map[string]webSession)
	}
	s.sessions[tok] = webSession{exp: time.Now().Add(12 * time.Hour), bmcCookie: bmcCookie, csrf: csrf}
	s.sessionsMu.Unlock()
	secure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: tok, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: 12 * 60 * 60, Secure: secure,
	})
}

func clientIP(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

func (s *Server) loginThrottled(r *http.Request) bool {
	s.failsMu.Lock()
	defer s.failsMu.Unlock()
	ip := clientIP(r)
	cut := time.Now().Add(-time.Minute)
	kept := s.fails[ip][:0]
	for _, t := range s.fails[ip] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	s.fails[ip] = kept
	return len(kept) >= 5
}

func (s *Server) recordLoginFail(r *http.Request) {
	s.failsMu.Lock()
	defer s.failsMu.Unlock()
	ip := clientIP(r)
	if s.fails == nil {
		s.fails = make(map[string][]time.Time)
	}
	s.fails[ip] = append(s.fails[ip], time.Now())
}

const loginHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>JViewer KVM — sign in</title>
<style>
  body { margin:0; min-height:100vh; display:flex; align-items:center; justify-content:center;
    background:#0c0e12; color:#d6dde8; font:14px system-ui,sans-serif; }
  .card { background:#141821; border:1px solid #262d38; border-radius:12px; padding:24px;
    width:min(340px,92vw); box-shadow:0 16px 40px rgba(0,0,0,.5); }
  h1 { font-size:16px; margin:0 0 4px; color:#fff; }
  h2 { font-size:13px; margin:16px 0 4px; color:#fff; }
  p { color:#8b96a5; margin:0 0 12px; font-size:13px; }
  p.hint { font-size:12px; margin:0 0 8px; }
  label { display:block; font-size:12px; color:#8b96a5; margin-bottom:10px; }
  input { width:100%; box-sizing:border-box; margin-top:4px; padding:9px 10px;
    background:#0d1117; color:#fff; border:1px solid #262d38; border-radius:8px; font:inherit; }
  input:focus { outline:2px solid #4f8cff; }
  input[type="file"] { color:#8b96a5; font-size:12px; padding:7px 10px; }
  button { width:100%; padding:9px; border:0; border-radius:8px; cursor:pointer;
    background:#1d4ed8; color:#fff; font:inherit; font-weight:600; }
  button:hover { background:#2563eb; }
  button.secondary { background:#1a212c; border:1px solid #262d38; }
  button.secondary:hover { background:#232c3b; }
  .err { color:#ff8f88; min-height:18px; margin-bottom:8px; font-size:13px; }
  details.more { margin-top:16px; border-top:1px solid #262d38; padding-top:12px; }
  details.more summary { cursor:pointer; color:#8b96a5; font-size:13px; padding:2px 0; }
  details.more summary:hover { color:#d6dde8; }
  form.opt { margin-top:14px; }
</style></head><body>
<div class="card">
  <h1>JViewer KVM</h1>
  <p>%SUB%</p>
  <div class="err">%MSG%</div>
  <form method="post" action="/login">
    <label>Username<input name="user" autocomplete="username" required></label>
    <label>Password<input name="pass" type="password" autocomplete="current-password" required></label>
    <button type="submit">Sign in</button>
  </form>
  <details class="more">
    <summary>More options</summary>
    <form class="opt" method="post" action="/login/jnlp" enctype="multipart/form-data">
      <h2>From JNLP file</h2>
      <p class="hint">Download the .jnlp launch file from the BMC web UI and upload it here.
      The embedded token is single-use, so use a fresh file.</p>
      <label>JNLP file<input type="file" name="jnlp" accept=".jnlp,text/xml,application/xml" required></label>
      <button type="submit" class="secondary">Connect from JNLP file</button>
    </form>
    <form class="opt" method="post" action="/login/token">
      <h2>By session token</h2>
      <p class="hint">Paste an existing BMC session token (the SessionCookie or webcookie
      from a BMC web session) instead of a password.</p>
      <label>BMC host<input name="bmcHost" value="%BMCHOST%" placeholder="192.0.2.10" autocomplete="off"></label>
      <label>Session token<input name="token" type="password" autocomplete="off" required></label>
      <button type="submit" class="secondary">Connect by session token</button>
    </form>
  </details>
</div>
</body></html>`

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		msg := ""
		switch r.URL.Query().Get("e") {
		case "1":
			msg = "Invalid username or password."
		case "2":
			if s.bmc != nil {
				msg = "Could not reach the BMC or start the KVM session. Try again."
			} else {
				msg = "Login failed. Try again."
			}
		case "3":
			msg = "The JNLP file could not be used to start a session. It may have expired — download a fresh one from the BMC."
		case "4":
			msg = "The session token was not accepted. Check the BMC host and token, or sign in with a password."
		case "5":
			msg = "Server-side session management is unavailable."
		}
		sub := "Sign in to access the console."
		if s.bmc != nil {
			sub = "Sign in with your BMC credentials."
		}
		bmcHost := ""
		if s.bmc != nil {
			bmcHost = s.bmc.HostPort()
		}
		html := strings.Replace(loginHTML, "%SUB%", sub, 1)
		html = strings.Replace(html, "%MSG%", msg, 1)
		html = strings.Replace(html, "%BMCHOST%", bmcHost, 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = io.WriteString(w, html)
	case http.MethodPost:
		if s.loginThrottled(r) {
			http.Error(w, "too many attempts, try again in a minute", http.StatusTooManyRequests)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Redirect(w, r, "/login?e=1", http.StatusFound)
			return
		}
		if s.bmc != nil {
			s.handleBMCLogin(w, r)
			return
		}
		gotHash := sha256.Sum256([]byte(r.FormValue("pass")))
		userOK := subtle.ConstantTimeCompare([]byte(r.FormValue("user")), []byte(s.authUser)) == 1
		passOK := subtle.ConstantTimeCompare(gotHash[:], s.authPassHash[:]) == 1
		if !userOK || !passOK {
			s.recordLoginFail(r)
			time.Sleep(250 * time.Millisecond)
			http.Redirect(w, r, "/login?e=1", http.StatusFound)
			return
		}
		s.failsMu.Lock()
		delete(s.fails, clientIP(r))
		s.failsMu.Unlock()
		s.newSession(w, r)
		http.Redirect(w, r, "/", http.StatusFound)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleBMCLogin forwards the submitted credentials to the BMC, fetches a
// fresh JNLP descriptor with the minted BMC session, and connects the KVM
// session before issuing our own session cookie.
func (s *Server) handleBMCLogin(w http.ResponseWriter, r *http.Request) {
	user, pass := r.FormValue("user"), r.FormValue("pass")
	cookie, csrf, err := s.bmc.Login(user, pass)
	if err != nil {
		s.recordLoginFail(r)
		if errors.Is(err, core.ErrLoginRejected) {
			time.Sleep(250 * time.Millisecond)
			http.Redirect(w, r, "/login?e=1", http.StatusFound)
		} else {
			log.Printf("BMC login: %v", err)
			http.Redirect(w, r, "/login?e=2", http.StatusFound)
		}
		return
	}
	data, err := s.bmc.FetchJNLP(cookie)
	if err != nil {
		s.recordLoginFail(r)
		log.Printf("BMC login: %v", err)
		http.Redirect(w, r, "/login?e=2", http.StatusFound)
		return
	}
	if s.sessionMgr != nil {
		if err := s.sessionMgr.ConnectJNLP(data); err != nil {
			s.recordLoginFail(r)
			log.Printf("BMC login: connect KVM session: %v", err)
			http.Redirect(w, r, "/login?e=2", http.StatusFound)
			return
		}
		s.sessionMgr.SetWebSession(s.bmc, cookie)
	}
	s.failsMu.Lock()
	delete(s.fails, clientIP(r))
	s.failsMu.Unlock()
	s.newSessionBMC(w, r, cookie, csrf)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	var sess webSession
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessionsMu.Lock()
		sess = s.sessions[c.Value]
		delete(s.sessions, c.Value)
		s.sessionsMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
	// Logout also ends the live KVM session (there is no separate
	// "disconnect" step): the user returns to the sign-in page, where the
	// JNLP-file / session-token options live, instead of being left on the
	// console with an upload prompt.
	if s.sessionMgr != nil {
		_ = s.sessionMgr.Disconnect()
	}
	if s.bmc != nil && sess.bmcCookie != "" {
		s.bmc.Logout(sess.bmcCookie, sess.csrf)
	}
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (s *Server) clearLoginFails(r *http.Request) {
	s.failsMu.Lock()
	delete(s.fails, clientIP(r))
	s.failsMu.Unlock()
}

// handleLoginJNLP signs in from an uploaded JNLP descriptor ("More
// options → From JNLP file"): it starts the KVM session from the file and,
// when auth is enabled, issues a web session so the user lands on the
// console instead of being asked for the file again.
func (s *Server) handleLoginJNLP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	if s.loginThrottled(r) {
		http.Error(w, "too many attempts, try again in a minute", http.StatusTooManyRequests)
		return
	}
	if s.sessionMgr == nil {
		http.Redirect(w, r, "/login?e=5", http.StatusFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		s.recordLoginFail(r)
		http.Redirect(w, r, "/login?e=3", http.StatusFound)
		return
	}
	f, _, err := r.FormFile("jnlp")
	if err != nil {
		s.recordLoginFail(r)
		http.Redirect(w, r, "/login?e=3", http.StatusFound)
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		s.recordLoginFail(r)
		http.Redirect(w, r, "/login?e=3", http.StatusFound)
		return
	}
	if err := s.sessionMgr.ConnectJNLP(data); err != nil {
		s.recordLoginFail(r)
		log.Printf("JNLP login: %v", err)
		http.Redirect(w, r, "/login?e=3", http.StatusFound)
		return
	}
	s.clearLoginFails(r)
	if s.authEnabled {
		s.newSession(w, r)
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// handleLoginToken signs in from a pasted session token ("More options →
// By session token"). The token is first tried as a BMC web-session cookie
// to fetch a fresh JNLP (which also enables BMC auto-reconnect and a BMC
// logout on sign-out); if the BMC does not accept it that way, it is tried
// directly as the JNLP webcookie for the given BMC host.
func (s *Server) handleLoginToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	if s.loginThrottled(r) {
		http.Error(w, "too many attempts, try again in a minute", http.StatusTooManyRequests)
		return
	}
	if s.sessionMgr == nil {
		http.Redirect(w, r, "/login?e=5", http.StatusFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/login?e=4", http.StatusFound)
		return
	}
	host := strings.TrimSpace(r.FormValue("bmcHost"))
	token := strings.TrimSpace(r.FormValue("token"))
	if token == "" {
		http.Redirect(w, r, "/login?e=4", http.StatusFound)
		return
	}
	client := s.bmc
	effectiveHost := host
	if host != "" {
		if s.webLoginFactory != nil {
			client = s.webLoginFactory(host)
		} else {
			client = nil // no factory: skip the JNLP fetch, go straight to direct token connect
		}
	} else if client != nil {
		effectiveHost = client.HostPort()
	}
	if client == nil && effectiveHost == "" {
		http.Redirect(w, r, "/login?e=4", http.StatusFound)
		return
	}
	var data []byte
	var err error
	if client != nil {
		data, err = client.FetchJNLP(token)
	} else {
		err = fmt.Errorf("no board web-login client available")
	}
	if err != nil {
		// Not a BMC web-session cookie (or the fetch otherwise failed):
		// try the token directly as the JNLP webcookie for this host.
		log.Printf("token login: fetch JNLP: %v; trying token as webcookie", err)
		if cerr := s.sessionMgr.ConnectToken(effectiveHost, token); cerr != nil {
			s.recordLoginFail(r)
			log.Printf("token login: connect by token: %v", cerr)
			http.Redirect(w, r, "/login?e=4", http.StatusFound)
			return
		}
		s.clearLoginFails(r)
		if s.authEnabled {
			s.newSession(w, r)
		}
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if err := s.sessionMgr.ConnectJNLP(data); err != nil {
		s.recordLoginFail(r)
		log.Printf("token login: connect KVM session: %v", err)
		http.Redirect(w, r, "/login?e=2", http.StatusFound)
		return
	}
	s.sessionMgr.SetWebSession(client, token)
	s.clearLoginFails(r)
	if s.authEnabled {
		s.newSessionBMC(w, r, token, "")
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleSessionConnect(w http.ResponseWriter, r *http.Request) {
	if s.sessionMgr == nil {
		http.Error(w, "session management unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		http.Error(w, "expected multipart form with jnlp file", http.StatusBadRequest)
		return
	}
	f, _, err := r.FormFile("jnlp")
	if err != nil {
		http.Error(w, "missing jnlp file", http.StatusBadRequest)
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.sessionMgr.ConnectJNLP(data); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSessionDisconnect(w http.ResponseWriter, r *http.Request) {
	if s.sessionMgr == nil {
		http.Error(w, "session management unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	if err := s.sessionMgr.Disconnect(); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSessionStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "get only", http.StatusMethodNotAllowed)
		return
	}
	st := SessionStatus{Connected: true}
	if s.sessionMgr != nil {
		st = s.sessionMgr.SessionStatus()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(st)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(indexHTML)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch, cancel := s.hub.Subscribe()
	defer cancel()
	// The BMC only sends video frames on screen change (or refresh), and
	// the hub may have no cached frame if nobody was watching. Ask for a
	// fresh frame when a viewer arrives so the console doesn't sit black
	// on a static host screen.
	_ = s.in.Refresh()
	// If the input backend can snapshot its current decoded frame (the
	// live KVM session can; demo cannot), publish it immediately — this
	// also covers BMCs that ignore refresh requests.
	if snap, ok := s.in.(interface{ SnapshotFrame() error }); ok {
		_ = snap.SnapshotFrame()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case b := <-ch:
			if _, err := fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(b)); err != nil {
				return
			}
			if _, err := w.Write(b); err != nil {
				return
			}
			if _, err := w.Write([]byte("\r\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

type keyRequest struct {
	Mod  int   `json:"mod"`
	Keys []int `json:"keys"`
}

func (s *Server) handleKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	var req keyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	keys := make([]byte, 0, len(req.Keys))
	for i, k := range req.Keys {
		if i >= 6 {
			break
		}
		keys = append(keys, byte(k))
	}
	if err := s.in.Keyboard(byte(req.Mod), keys); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type mouseRelRequest struct {
	Buttons int `json:"buttons"`
	DX      int `json:"dx"`
	DY      int `json:"dy"`
	Wheel   int `json:"wheel"`
}

func clamp8(v int) int8 {
	if v > 127 {
		return 127
	}
	if v < -127 {
		return -127
	}
	return int8(v)
}

func (s *Server) handleMouseRel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	var req mouseRelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.in.MouseRelative(byte(req.Buttons), clamp8(req.DX), clamp8(req.DY), clamp8(req.Wheel)); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type mouseAbsRequest struct {
	Buttons int     `json:"buttons"`
	FX      float64 `json:"fx"`
	FY      float64 `json:"fy"`
	Wheel   int     `json:"wheel"`
}

func (s *Server) handleMouseAbs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	var req mouseAbsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.in.MouseAbsolute(byte(req.Buttons), req.FX, req.FY, clamp8(req.Wheel)); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type mouseModeRequest struct {
	Mode int `json:"mode"` // 1=relative, 2=absolute, 3=other
}

func (s *Server) handleMouseMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	var req mouseModeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.in.SetMouseMode(byte(req.Mode)); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePowerStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "get only", http.StatusMethodNotAllowed)
		return
	}
	st, err := s.in.PowerStatus()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(map[string]int{"status": st})
}

type powerControlRequest struct {
	Action string `json:"action"` // "on" | "off" | "cycle" | "reset" | "orderly"
}

func (s *Server) handlePowerControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	var req powerControlRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var cmd byte
	switch req.Action {
	case "on":
		cmd = core.PowerCmdOn
	case "off":
		cmd = core.PowerCmdOffImmediate
	case "cycle":
		cmd = core.PowerCmdCycle
	case "reset":
		cmd = core.PowerCmdHardReset
	case "orderly":
		cmd = core.PowerCmdOrderlyShutdown
	default:
		http.Error(w, "unknown power action", http.StatusBadRequest)
		return
	}
	if err := s.in.PowerControl(cmd); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	if err := s.in.Refresh(); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type mediaMountRequest struct {
	Kind     string `json:"kind"` // "cdrom" | "hd" | "fd"
	Path     string `json:"path"`
	ReadOnly bool   `json:"readOnly"`
}

func (s *Server) handleMediaMount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	var req mediaMountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.media.Mount(req.Kind, req.Path, req.ReadOnly); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type mediaEjectRequest struct {
	Kind string `json:"kind"`
}

func (s *Server) handleMediaEject(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return
	}
	var req mediaEjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.media.Eject(req.Kind); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMediaStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "get only", http.StatusMethodNotAllowed)
		return
	}
	st := s.media.Status()
	if st == nil {
		st = []MediaStatus{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

// primaryIP returns this machine's first non-loopback IP address
// (IPv4 preferred), or "" if none is found.
func primaryIP() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, want4 := range []bool{true, false} {
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP
			if want4 {
				ip = ip.To4()
				if ip == nil {
					continue
				}
			}
			if ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || !ip.IsGlobalUnicast() {
				continue
			}
			return ip.String()
		}
	}
	return ""
}

// Serving logs the address the server is listening on. Wildcard
// (public) binds are shown with this machine's own IP, loopback
// binds as localhost — never an empty host.
func Serving(addr string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		log.Printf("KVM web UI on http://%s/", addr)
		return
	}
	switch {
	case host == "" || host == "*" || host == "0.0.0.0" || host == "::":
		if ip := primaryIP(); ip != "" {
			host = ip
		} else {
			host = "localhost"
		}
	case host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost"):
		host = "localhost"
	}
	log.Printf("KVM web UI on http://%s/", net.JoinHostPort(host, port))
}

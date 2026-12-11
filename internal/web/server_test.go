package web

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"javawsviewer/internal/core"
)

type fakeInput struct{}

func (fakeInput) Keyboard(mod byte, keys []byte) error                   { return nil }
func (fakeInput) MouseRelative(b byte, dx, dy, wheel int8) error         { return nil }
func (fakeInput) MouseAbsolute(b byte, fx, fy float64, wheel int8) error { return nil }
func (fakeInput) SetMouseMode(mode byte) error                           { return nil }
func (fakeInput) Refresh() error                                         { return nil }
func (fakeInput) PowerStatus() (int, error)                              { return 1, nil }
func (fakeInput) PowerControl(cmd byte) error                            { return nil }

type fakeSessionManager struct {
	jnlpData     []byte
	tokenHost    string
	tokenValue   string
	disconnected bool
	bmcCookie    string
	connectJNLP  bool
	connectToken bool
}

func (f *fakeSessionManager) ConnectJNLP(data []byte) error {
	f.connectJNLP = true
	f.jnlpData = append([]byte(nil), data...)
	return nil
}

func (f *fakeSessionManager) ConnectToken(host, token string) error {
	f.connectToken = true
	f.tokenHost = host
	f.tokenValue = token
	return nil
}

func (f *fakeSessionManager) Disconnect() error {
	f.disconnected = true
	return nil
}

func (f *fakeSessionManager) SessionStatus() SessionStatus {
	return SessionStatus{Connected: true, Host: "192.168.1.6"}
}

func (f *fakeSessionManager) SetWebSession(login core.WebLogin, cookie string) {
	f.bmcCookie = cookie
}

// fakeWebLogin is a stand-in board login client for tests.
type fakeWebLogin struct{ hostport string }

func (f fakeWebLogin) Login(user, pass string) (string, string, error) {
	return "", "", errors.New("not implemented")
}
func (f fakeWebLogin) FetchJNLP(sessionCookie string) ([]byte, error) {
	return nil, errors.New("not implemented")
}
func (f fakeWebLogin) Logout(sessionCookie, csrf string) {}
func (f fakeWebLogin) HostPort() string                  { return f.hostport }

func newTestServer(enable func(s *Server)) (*Server, *fakeSessionManager) {
	mgr := &fakeSessionManager{}
	s := New(NewHub(), fakeInput{}, nil)
	s.SetSessionManager(mgr)
	if enable != nil {
		enable(s)
	}
	return s, mgr
}

func TestLoginPageHasMoreOptions(t *testing.T) {
	s, _ := newTestServer(func(s *Server) {
		s.EnableBMCAuth(fakeWebLogin{hostport: "192.168.1.6:443"}, nil)
	})
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"More options",
		`action="/login/jnlp"`,
		"Connect from JNLP file",
		`action="/login/token"`,
		"Connect by session token",
		`value="192.168.1.6:443"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("login page missing %q", want)
		}
	}
}

func TestLoginJNLPConnectsAndIssuesSession(t *testing.T) {
	s, mgr := newTestServer(func(s *Server) {
		s.EnableAuth("admin", "secret")
	})
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("jnlp", "jviewer.jnlp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("<jnlp></jnlp>")); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/login/jnlp", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("POST /login/jnlp = %d, want 302 (body: %s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("redirect = %q, want /", loc)
	}
	if !mgr.connectJNLP || !bytes.Contains(mgr.jnlpData, []byte("</jnlp>")) {
		t.Errorf("ConnectJNLP not called with uploaded file (called=%v data=%q)", mgr.connectJNLP, mgr.jnlpData)
	}
	if !strings.Contains(rec.Header().Get("Set-Cookie"), sessionCookie+"=") {
		t.Errorf("no web session cookie issued: %q", rec.Header().Get("Set-Cookie"))
	}
}

func TestLoginTokenFallsBackToDirectConnect(t *testing.T) {
	s, mgr := newTestServer(func(s *Server) {
		s.EnableAuth("admin", "secret")
	})
	form := url.Values{"bmcHost": {"127.0.0.1:1"}, "token": {"tok123"}}
	req := httptest.NewRequest(http.MethodPost, "/login/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("POST /login/token = %d, want 302 (body: %s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("redirect = %q, want / (fetch should have failed and fallen back to direct token connect)", loc)
	}
	if !mgr.connectToken || mgr.tokenHost != "127.0.0.1:1" || mgr.tokenValue != "tok123" {
		t.Errorf("ConnectToken not called correctly (called=%v host=%q token=%q)", mgr.connectToken, mgr.tokenHost, mgr.tokenValue)
	}
}

func TestLogoutDisconnectsKVM(t *testing.T) {
	s, mgr := newTestServer(func(s *Server) {
		s.EnableAuth("admin", "secret")
	})
	// Issue a web session, then log out with it.
	rec0 := httptest.NewRecorder()
	s.newSession(rec0, httptest.NewRequest(http.MethodGet, "/login", nil))
	cookie := rec0.Header().Get("Set-Cookie")
	if cookie == "" {
		t.Fatal("newSession did not set a cookie")
	}
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.Header.Set("Cookie", strings.Split(cookie, ";")[0])
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("POST /logout = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/login" {
		t.Errorf("redirect = %q, want /login", loc)
	}
	if !mgr.disconnected {
		t.Error("logout did not disconnect the KVM session")
	}
	if s.validSession(req) {
		t.Error("session still valid after logout")
	}
}

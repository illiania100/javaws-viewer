package webui

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"javawsviewer/internal/core"
)

// Client talks to the AMI MegaRAC web UI RPC endpoints so that the
// username/password typed into this UI can be forwarded to the BMC itself:
// the BMC mints a web session (via create.asp), and that session cookie
// then authorizes fetching a fresh JViewer JNLP descriptor. It implements
// core.WebLogin; refusals wrap core.ErrLoginRejected and dead sessions
// wrap core.ErrWebSessionExpired.
type Client struct {
	base     string // e.g. https://192.168.1.6:443
	hostport string // host:port for raw dials (JNLP fetch)
	host     string // authority for the Host header
	tlsConf  *tls.Config
	http     *http.Client
}

var (
	reHAPIStatus = regexp.MustCompile(`HAPI_STATUS\s*:\s*(-?\d+)`)
	reCookie     = regexp.MustCompile(`'SESSION_COOKIE'\s*:\s*'([^']*)'`)
	reCSRF       = regexp.MustCompile(`'CSRFTOKEN'\s*:\s*'([^']*)'`)
)

// NewClient builds a client for a BMC host. host may be a bare IP/hostname,
// host:port, or a full https:// URL.
func NewClient(host string) *Client {
	host = strings.TrimSpace(host)
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	base := host
	hostport := ""
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		if u.Port() == "" {
			u.Host = net.JoinHostPort(u.Hostname(), "443")
		}
		base = strings.TrimSuffix(u.String(), "/")
		hostport = u.Host
	}
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// The BMC only offers TLS 1.2 with plain-RSA key exchange ciphers.
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			MaxVersion:         tls.VersionTLS12,
			CipherSuites:       []uint16{tls.TLS_RSA_WITH_AES_256_GCM_SHA384, tls.TLS_RSA_WITH_AES_128_GCM_SHA256},
			InsecureSkipVerify: true, // BMC ships a self-signed cert
		},
	}
	return &Client{
		base:     base,
		hostport: hostport,
		host:     hostport,
		tlsConf:  tr.TLSClientConfig,
		http: &http.Client{
			Transport: tr,
			Timeout:   20 * time.Second,
			// Don't follow redirects (e.g. to session_expired.html); the
			// caller wants to see the raw status.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// encodeSpecial mirrors xmit.encodespecial() in the BMC's xmit.js: only
// %, +, & and # are percent-encoded; everything else passes through raw.
func encodeSpecial(s string) string {
	return strings.NewReplacer(
		"%", "%25",
		"+", "%2B",
		"&", "%26",
		"#", "%23",
	).Replace(s)
}

// parseWebSession extracts SESSION_COOKIE / CSRFTOKEN / HAPI_STATUS from a
// create.asp response body (JavaScript-object-literal syntax, not JSON).
func parseWebSession(body []byte) (cookie, csrf string, hapi int, hasHAPI bool) {
	if m := reCookie.FindSubmatch(body); m != nil {
		cookie = string(m[1])
	}
	if m := reCSRF.FindSubmatch(body); m != nil {
		csrf = string(m[1])
	}
	if m := reHAPIStatus.FindSubmatch(body); m != nil {
		if n, err := strconv.Atoi(string(m[1])); err == nil {
			hapi, hasHAPI = n, true
		}
	}
	return cookie, csrf, hapi, hasHAPI
}

// Login forwards credentials to the BMC's /rpc/WEBSES/create.asp and returns
// the minted web session cookie (and CSRF token).
func (c *Client) Login(user, pass string) (cookie, csrf string, err error) {
	form := "WEBVAR_USERNAME=" + encodeSpecial(user) + "&WEBVAR_PASSWORD=" + encodeSpecial(pass)
	req, err := http.NewRequest(http.MethodPost, c.base+"/rpc/WEBSES/create.asp", strings.NewReader(form))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "javawsviewer")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("BMC login request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", "", fmt.Errorf("BMC login response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("BMC login: HTTP %d", resp.StatusCode)
	}
	cookie, csrf, hapi, hasHAPI := parseWebSession(body)
	if hasHAPI && hapi != 0 {
		return "", "", fmt.Errorf("%w (HAPI_STATUS %d)", core.ErrLoginRejected, hapi)
	}
	if cookie == "" || strings.HasPrefix(cookie, "Failure_Login") {
		return "", "", fmt.Errorf("%w", core.ErrLoginRejected)
	}
	return cookie, csrf, nil
}

// FetchJNLP downloads a fresh JViewer descriptor using a BMC web session
// cookie obtained from Login.
//
// This deliberately bypasses the high-level HTTP client for the transfer
// itself: the BMC's old GoAhead server sends a stale Content-Length for the
// dynamically generated JNLP (computed from the template before token
// substitution), so a standard client truncates the XML mid-file — browsers
// and Java Web Start are unaffected because they read to connection close.
// We therefore read the body past the declared Content-Length (short grace
// read) and handle chunked/gzip ourselves.
//
// The query string is essential: without it the generator splices a
// "Unable to find JNLP String" error into the descriptor and closes. The
// web UI's jviewer_launch.html builds the URL as
// "/Java/jviewer.jnlp?EXTRNIP=<bmc-host>&JNLPSTR=JViewer"; missing EXTRNIP
// similarly yields "Unable to find EXTERN IP String".
func (c *Client) FetchJNLP(sessionCookie string) ([]byte, error) {
	d := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config:    c.tlsConf,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	conn, err := d.DialContext(ctx, "tcp", c.hostport)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("fetch JNLP: dial %s: %w", c.hostport, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))

	bmcIP := c.host
	if h, _, err := net.SplitHostPort(c.hostport); err == nil {
		bmcIP = h
	}
	var reqText strings.Builder
	fmt.Fprintf(&reqText, "GET /Java/jviewer.jnlp?EXTRNIP=%s&JNLPSTR=JViewer HTTP/1.1\r\n", bmcIP)
	fmt.Fprintf(&reqText, "Host: %s\r\n", c.host)
	fmt.Fprintf(&reqText, "User-Agent: Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36\r\n")
	fmt.Fprintf(&reqText, "Accept: */*\r\n")
	fmt.Fprintf(&reqText, "Accept-Encoding: gzip\r\n")
	fmt.Fprintf(&reqText, "Referer: %s/index.html\r\n", c.base)
	fmt.Fprintf(&reqText, "Cookie: SessionCookie=%s; BMC_IP_ADDR=%s\r\n", sessionCookie, bmcIP)
	fmt.Fprintf(&reqText, "Connection: close\r\n\r\n")
	if _, err := io.WriteString(conn, reqText.String()); err != nil {
		return nil, fmt.Errorf("fetch JNLP: %w", err)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, fmt.Errorf("fetch JNLP: %w", err)
	}
	var raw bytes.Buffer
	_, readErr := io.Copy(&raw, io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	chunked := strings.Contains(strings.ToLower(resp.Header.Get("Transfer-Encoding")), "chunked")
	if !chunked {
		// Grace read: pick up any bytes beyond the declared Content-Length
		// (stale on this BMC) until the server closes or briefly stalls.
		_ = conn.SetDeadline(time.Now().Add(750 * time.Millisecond))
		extra, _ := io.ReadAll(io.LimitReader(br, 4<<20))
		raw.Write(extra)
	}
	body := raw.Bytes()
	hdrInfo := fmt.Sprintf("status=%d Content-Length=%q Transfer-Encoding=%q Content-Encoding=%q",
		resp.StatusCode, resp.Header.Get("Content-Length"), resp.Header.Get("Transfer-Encoding"), resp.Header.Get("Content-Encoding"))
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("fetch JNLP: %w (%s)", core.ErrWebSessionExpired, hdrInfo)
		}
		return nil, fmt.Errorf("fetch JNLP: HTTP %d (%s)", resp.StatusCode, hdrInfo)
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("fetch JNLP: gzip: %w (%s)", err, hdrInfo)
		}
		body, _ = io.ReadAll(io.LimitReader(gz, 4<<20))
		_ = gz.Close()
	}
	if !bytes.Contains(body, []byte("</jnlp>")) {
		if bytes.Contains(body, []byte("<jnlp")) {
			return nil, fmt.Errorf("fetch JNLP: truncated descriptor (%d bytes received, readErr=%v, %s)", len(body), readErr, hdrInfo)
		}
		return nil, fmt.Errorf("fetch JNLP: response is not a JNLP descriptor (%d bytes, %s)", len(body), hdrInfo)
	}
	return body, nil
}

// Logout ends a BMC web session (best effort).
func (c *Client) Logout(sessionCookie, csrf string) {
	req, err := http.NewRequest(http.MethodGet, c.base+"/rpc/WEBSES/logout.asp", nil)
	if err != nil {
		return
	}
	req.Header.Set("Cookie", "SessionCookie="+sessionCookie)
	if csrf != "" {
		req.Header.Set("CSRFTOKEN", csrf)
	}
	req.Header.Set("User-Agent", "javawsviewer")
	resp, err := c.http.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
	}
}

// HostPort returns the BMC authority (host:port) used for dials.
func (c *Client) HostPort() string { return c.hostport }

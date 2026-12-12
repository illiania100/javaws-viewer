// Command jnlp2html5 is a board-generic replacement for vendor
// javaws (JNLP) KVM console viewers: it parses a .jnlp launch
// descriptor, connects to the board's KVM service, decodes the video
// stream, and serves the console (keyboard/mouse/power/virtual media)
// in a browser.
//
// The viewer core (internal/session, internal/web, internal/core) is
// board-independent. Board-specific behavior is provided by a
// board.Driver registered in internal/boards/<id>; this command only
// selects a driver (-board) and wires it to the web UI. The AMI
// MegaRAC driver is imported below for its registration side effect;
// additional boards are added the same way (see docs/adding-a-board.md).
package main

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"jnlp2html5/internal/board"
	// Board drivers register themselves from init(). Add new boards here.
	_ "jnlp2html5/internal/boards/ami"
	"jnlp2html5/internal/jnlp"
	"jnlp2html5/internal/session"
	"jnlp2html5/internal/web"
)

// Build metadata, set via -ldflags by the Makefile.
var (
	version = "dev"
	commit  = ""
	date    = ""
)

func versionString() string {
	if commit == "" && date == "" {
		return version
	}
	return fmt.Sprintf("%s (%s %s)", version, commit, date)
}

// envFirst returns the first non-empty environment variable among names.
func envFirst(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

// envBool reports whether the first non-empty named environment
// variable parses as a truthy boolean (1/true/yes/on).
func envBool(names ...string) bool {
	switch strings.ToLower(strings.TrimSpace(envFirst(names...))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func isWildcardHost(host string) bool {
	return host == "" || host == "*" || host == "0.0.0.0" || host == "::"
}

// resolveListenAddr applies the localhost-only default: a wildcard
// listen address (:8080, 0.0.0.0:8080, [::]:8080, or a bare port)
// binds all interfaces only when allowRemote is set, and loopback
// (127.0.0.1) otherwise. An explicitly named host (127.0.0.1,
// localhost, a LAN IP, ::1, …) is used unchanged. An empty addr stays
// empty (no web UI / capture mode). Unparsable addresses are returned
// unchanged so the HTTP server reports the original error.
func resolveListenAddr(addr string, allowRemote bool) string {
	if addr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		if _, perr := strconv.Atoi(addr); perr != nil {
			return addr
		}
		host, port = "", addr
	}
	if isWildcardHost(host) && !allowRemote {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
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

// listenURL renders the URL a user should open for a listen address.
// A wildcard bind (public mode: ":8080", "0.0.0.0:8080", "[::]:8080")
// is shown with this machine's own IP; loopback binds are shown as
// localhost, never the empty host of ":8080"; explicit hosts are
// shown as written.
func listenURL(addr string, tls bool) string {
	return listenURLWithIP(addr, tls, primaryIP())
}

func listenURLWithIP(addr string, tls bool, machineIP string) string {
	scheme := "http"
	if tls {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr + "/"
	}
	switch {
	case isWildcardHost(host):
		if machineIP != "" {
			host = machineIP
		} else {
			host = "localhost"
		}
	case host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost"):
		host = "localhost"
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/"
}

func main() {
	boardF := flag.String("board", "", "board driver id (or JNLP2HTML5_BOARD/JNLP2HTML5_BOARD; see -list-boards)")
	listBoardsF := flag.Bool("list-boards", false, "list registered board drivers and exit")
	jnlpPath := flag.String("jnlp", "", "path to the .jnlp launch descriptor (empty with -serve = wait for a JNLP upload in the web UI)")
	outDir := flag.String("out", "testdata", "directory for captured PNG frames")
	maxFrames := flag.Int("frames", 5, "number of frames to capture before exiting (capture mode, no -serve)")
	serve := flag.String("serve", "", "HTTP listen address for the web UI, e.g. :8080 (a wildcard address binds localhost only unless -allow-remote is set; or JNLP2HTML5_SERVE)")
	addrF := flag.String("addr", "", "alias for -serve (or JNLP2HTML5_ADDR)")
	var allowRemote bool
	flag.BoolVar(&allowRemote, "allow-remote", false, "allow remote (non-localhost) connections to the web UI: wildcard listen addresses such as :8080 bind all interfaces instead of 127.0.0.1 (or JNLP2HTML5_ALLOW_REMOTE/JNLP2HTML5_PUBLIC)")
	flag.BoolVar(&allowRemote, "public", false, "alias for -allow-remote")
	demo := flag.Bool("demo", false, "serve a synthetic test pattern instead of connecting (no board needed)")
	authUserF := flag.String("auth-user", "", "web UI username (or JNLP2HTML5_AUTH_USER); only used when -bmc is unset")
	authPassF := flag.String("auth-pass", "", "web UI password (or JNLP2HTML5_AUTH_PASS)")
	bmcF := flag.String("bmc", "", "board host for forwarding login credentials to the board itself, e.g. 192.0.2.10 (or JNLP2HTML5_BMC/JNLP2HTML5_BMC); when set, the web UI login uses board credentials and fetches a fresh JNLP automatically")
	tlsCertF := flag.String("tls-cert", "", "TLS certificate file for HTTPS web UI (needs -tls-key; or JNLP2HTML5_TLS_CERT)")
	tlsKeyF := flag.String("tls-key", "", "TLS private key file for HTTPS web UI (needs -tls-cert; or JNLP2HTML5_TLS_KEY)")
	quietF := flag.Bool("quiet", false, "suppress per-packet/per-frame diagnostics")
	cdromPath := flag.String("cdrom", "", "path to ISO image to mount as CD-ROM (empty = none; or JNLP2HTML5_CDROM)")
	hdPath := flag.String("hd", "", "path to hard disk image to mount (empty = none; or JNLP2HTML5_HD)")
	fdPath := flag.String("fd", "", "path to floppy image to mount (empty = none; or JNLP2HTML5_FD)")
	cdWritable := flag.Bool("cd-writable", false, "mount CD-ROM writable (default read-only)")
	hdWritable := flag.Bool("hd-writable", false, "mount hard disk writable (default read-only)")
	fdWritable := flag.Bool("fd-writable", false, "mount floppy writable (default read-only)")
	versionF := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *versionF {
		fmt.Println(versionString())
		return
	}
	if *listBoardsF {
		for _, id := range board.List() {
			drv, err := board.Get(id)
			if err != nil {
				continue
			}
			p := drv.Profile()
			fmt.Printf("%s\t%s (%s)\n", p.ID, p.Name, p.Vendor)
			if p.Description != "" {
				fmt.Printf("  %s\n", p.Description)
			}
			fmt.Printf("  video=%s media=%s weblogin=%s legacyTLS=%v defaultKVM=%d (secure=%v) singlePort=%v\n",
				p.Video, p.Media, p.WebLogin, p.LegacyTLS, p.DefaultKVMPort, p.DefaultKVMSecure, p.DefaultSinglePort)
		}
		return
	}

	// Resolve the board driver: -board > $JNLP2HTML5_BOARD >
	// "ami" if registered, else the sole registered driver.
	boardID := *boardF
	if boardID == "" {
		boardID = envFirst("JNLP2HTML5_BOARD")
	}
	if boardID == "" {
		if _, err := board.Get("ami"); err == nil {
			boardID = "ami"
		} else if ids := board.List(); len(ids) == 1 {
			boardID = ids[0]
		} else {
			fmt.Fprintln(os.Stderr, "error: -board is required (registered:", strings.Join(board.List(), ", "), ")")
			os.Exit(1)
		}
	}
	drv, err := board.Get(boardID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	if *addrF != "" && *serve == "" {
		*serve = *addrF
	}
	if *serve == "" {
		*serve = envFirst("JNLP2HTML5_SERVE", "JNLP2HTML5_ADDR")
	}
	// -allow-remote/-public > environment, unless the flag was set
	// explicitly (so an explicit -allow-remote=false wins over the env).
	remoteFlagSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "allow-remote" || f.Name == "public" {
			remoteFlagSet = true
		}
	})
	if !remoteFlagSet && envBool("JNLP2HTML5_ALLOW_REMOTE", "JNLP2HTML5_PUBLIC") {
		allowRemote = true
	}
	if *demo && *serve == "" {
		*serve = ":8080"
	}
	*serve = resolveListenAddr(*serve, allowRemote)
	tlsCert := *tlsCertF
	if tlsCert == "" {
		tlsCert = envFirst("JNLP2HTML5_TLS_CERT")
	}
	tlsKey := *tlsKeyF
	if tlsKey == "" {
		tlsKey = envFirst("JNLP2HTML5_TLS_KEY")
	}
	if (tlsCert == "") != (tlsKey == "") {
		fmt.Fprintln(os.Stderr, "error: -tls-cert and -tls-key must be set together")
		os.Exit(1)
	}
	if *cdromPath == "" {
		*cdromPath = envFirst("JNLP2HTML5_CDROM")
	}
	if *hdPath == "" {
		*hdPath = envFirst("JNLP2HTML5_HD")
	}
	if *fdPath == "" {
		*fdPath = envFirst("JNLP2HTML5_FD")
	}

	authUser := *authUserF
	if authUser == "" {
		authUser = envFirst("JNLP2HTML5_AUTH_USER")
	}
	authPass := *authPassF
	if authPass == "" {
		authPass = envFirst("JNLP2HTML5_AUTH_PASS")
	}
	if authPass != "" && authUser == "" {
		authUser = "admin"
	}
	bmcHost := *bmcF
	if bmcHost == "" {
		bmcHost = envFirst("JNLP2HTML5_BMC")
	}
	if authUser != "" && authPass == "" && bmcHost == "" {
		fmt.Fprintln(os.Stderr, "error: -auth-user set but no password (pass -auth-pass or JNLP2HTML5_AUTH_PASS)")
		os.Exit(1)
	}
	if bmcHost != "" && authPass != "" {
		fmt.Println("note: -bmc and -auth-pass both set; board credential forwarding takes precedence")
	}

	session.SetQuiet(*quietF)

	switch {
	case *demo:
		err = runDemo(*serve, drv, authUser, authPass, bmcHost, tlsCert, tlsKey, allowRemote)
	default:
		err = run(drv, *jnlpPath, *outDir, *maxFrames, *serve, *cdromPath, *hdPath, *fdPath, !*cdWritable, !*hdWritable, !*fdWritable, authUser, authPass, bmcHost, tlsCert, tlsKey)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(drv board.Driver, jnlpPath, outDir string, maxFrames int, serveAddr string, cdromPath, hdPath, fdPath string, cdReadOnly, hdReadOnly, fdReadOnly bool, authUser, authPass, bmcHost, tlsCert, tlsKey string) error {
	var hub *web.Hub
	if serveAddr != "" {
		hub = web.NewHub()
	}
	sess := session.New(hub, drv)

	if serveAddr != "" {
		if authUser == "" && bmcHost == "" {
			fmt.Println("warning: web UI has no authentication; set -bmc <board-host> (forward board credentials) or -auth-user/-auth-pass before exposing it")
		}
		if tlsCert == "" && (bmcHost != "" || authUser != "") {
			fmt.Println("note: web UI is served over HTTP; credentials are sent unencrypted. Set -tls-cert/-tls-key or restrict network access.")
		}
		srv := startWeb(serveAddr, hub, sess, sess, sess, drv, authUser, authPass, bmcHost, tlsCert, tlsKey)
		defer srv.Close()
	} else {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
	}

	if jnlpPath != "" {
		cfg, err := jnlp.ParseFileWithArgs(jnlpPath, drv.Profile().JNLPArgs)
		if err != nil {
			return err
		}
		fmt.Printf("board %s: target %s kvmport=%d webSecPort=%d singlePort=%v\n",
			drv.Profile().ID, cfg.Host, cfg.KVMPort, cfg.WebSecurePort, cfg.SinglePort)
		// CLI-flag media mounts wait (inside Connect) for the video
		// session to be validated before opening media services.
		mounts := &session.CLIMounts{CD: cdromPath, HD: hdPath, FD: fdPath, CDRO: cdReadOnly, HDRO: hdReadOnly, FDRO: fdReadOnly}
		if err := sess.Connect(cfg, serveAddr == "", outDir, maxFrames, mounts); err != nil {
			return err
		}
		defer sess.Close()
	} else if serveAddr == "" {
		return fmt.Errorf("-jnlp is required unless -serve, -bmc, or -demo is set (the web UI accepts JNLP uploads, session tokens, or board logins via -bmc)")
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	if serveAddr != "" {
		<-sig
		fmt.Println("interrupted")
		return nil
	}
	select {
	case <-sess.Done():
	case <-sig:
		fmt.Println("interrupted")
	case <-time.After(30 * time.Second):
		fmt.Println("timeout")
	}
	return nil
}

// startWeb builds the HTTP server: drv supplies the board web-login
// client (credential forwarding and arbitrary-host token login); when
// bmcHost is empty, drv still backs the session-token login factory.
func startWeb(addr string, hub *web.Hub, in web.Input, media web.Media, mgr web.SessionManager, drv board.Driver, authUser, authPass, bmcHost, tlsCert, tlsKey string) *http.Server {
	ws := web.New(hub, in, media)
	ws.SetVersion(versionString())
	if mgr != nil {
		ws.SetSessionManager(mgr)
	}
	if bmcHost != "" {
		ws.EnableBMCAuth(drv.NewWebLogin(bmcHost), drv.NewWebLogin)
	} else {
		if drv != nil {
			ws.SetWebLoginFactory(drv.NewWebLogin)
		}
		if authUser != "" {
			ws.EnableAuth(authUser, authPass)
		}
	}
	// Timeouts for a long-running server; no WriteTimeout because
	// /stream.mjpg is a long-lived response.
	srv := &http.Server{
		Addr:              addr,
		Handler:           ws.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		var err error
		if tlsCert != "" && tlsKey != "" {
			err = srv.ListenAndServeTLS(tlsCert, tlsKey)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			fmt.Println("web server:", err)
		}
	}()
	boardID := ""
	if drv != nil {
		boardID = drv.Profile().ID
	}
	fmt.Printf("KVM web UI on %s (board %s, version %s)\n", listenURL(addr, tlsCert != "" && tlsKey != ""), boardID, versionString())
	return srv
}

// demoInput logs input events and is used by -demo.
type demoInput struct{}

func (demoInput) Keyboard(mod byte, keys []byte) error {
	fmt.Printf("[input] key mod=0x%02x keys=%v\n", mod, keys)
	return nil
}
func (demoInput) MouseRelative(b byte, dx, dy, wheel int8) error {
	fmt.Printf("[input] mouse rel btn=%d dx=%d dy=%d wheel=%d\n", b, dx, dy, wheel)
	return nil
}
func (demoInput) MouseAbsolute(b byte, fx, fy float64, wheel int8) error {
	fmt.Printf("[input] mouse abs btn=%d fx=%.4f fy=%.4f wheel=%d\n", b, fx, fy, wheel)
	return nil
}
func (demoInput) SetMouseMode(mode byte) error {
	fmt.Printf("[input] mouse mode=%d\n", mode)
	return nil
}
func (demoInput) PowerStatus() (int, error) { return 1, nil }
func (demoInput) PowerControl(cmd byte) error {
	fmt.Printf("[input] power control cmd=%d\n", cmd)
	return nil
}
func (demoInput) Refresh() error { return nil }

func runDemo(serveAddr string, drv board.Driver, authUser, authPass, bmcHost, tlsCert, tlsKey string, allowRemote bool) error {
	if serveAddr == "" {
		serveAddr = ":8080"
	}
	serveAddr = resolveListenAddr(serveAddr, allowRemote)
	hub := web.NewHub()
	srv := startWeb(serveAddr, hub, demoInput{}, nil, nil, drv, authUser, authPass, bmcHost, tlsCert, tlsKey)
	defer srv.Close()

	const w, h = 800, 600
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var t int
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for {
		select {
		case <-stop:
			return nil
		case <-ticker.C:
			if hub.Subscribers() == 0 {
				continue
			}
			t++
			paintDemo(img, t)
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
				continue
			}
			hub.Publish(buf.Bytes(), w, h)
		}
	}
}

func paintDemo(img *image.NRGBA, t int) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := uint8((x + t*3) & 0xFF)
			g := uint8((y + t*2) & 0xFF)
			b := uint8((x + y + t) & 0xFF)
			i := img.PixOffset(x, y)
			img.Pix[i+0] = r
			img.Pix[i+1] = g
			img.Pix[i+2] = b
			img.Pix[i+3] = 255
		}
	}
	bx := (t * 7) % (w - 120)
	by := (t * 5) % (h - 120)
	for y := by; y < by+100 && y < h; y++ {
		for x := bx; x < bx+100 && x < w; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i+0], img.Pix[i+1], img.Pix[i+2] = 255, 255, 255
		}
	}
}

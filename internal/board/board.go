// Package board is the extension point of the viewer: a Driver produces
// every board-specific piece (KVM transport/protocol, video codec,
// virtual media, web login), and a Profile declaratively describes the
// board (JNLP argument names, default ports/security, protocol IDs).
//
// Concrete drivers live in internal/boards/<id> and register themselves
// from init(); the command imports them for side effects. Adding a board
// means adding a new internal/boards/<id> package — see
// docs/adding-a-board.md.
package board

import (
	"fmt"
	"sort"
	"sync"

	"javawsviewer/internal/core"
	"javawsviewer/internal/jnlp"
)

// Profile declaratively describes a board family.
type Profile struct {
	// ID is the registry key and -board flag value (e.g. "ami").
	ID string
	// Name is the human-readable board name.
	Name string
	// Vendor is the board vendor.
	Vendor string
	// Description is a one-line summary of the board's protocols.
	Description string

	// JNLPArgs maps launch-config fields to JNLP argument names.
	JNLPArgs jnlp.ArgNames

	// Defaults used when connecting from a bare session token (no JNLP).
	DefaultKVMPort       int
	DefaultKVMSecure     bool
	DefaultWebSecurePort int
	DefaultWebSecure     bool
	DefaultSinglePort    bool

	// LegacyTLS reports whether the board only offers legacy TLS
	// (TLS 1.2 with plain-RSA key exchange, self-signed certificate).
	LegacyTLS bool

	// Protocol identifiers, for display/diagnostics.
	Video    string // e.g. "ami-soc"
	Media    string // e.g. "ami-iusb"
	WebLogin string // e.g. "ami-rpc"
}

// TokenConfig builds the connect config for a bare session-token login
// (host + token, no JNLP) from the profile defaults.
func (p Profile) TokenConfig(host, token string) *jnlp.Config {
	return &jnlp.Config{
		Host:          host,
		KVMToken:      token,
		KVMTokenType:  0,
		KVMPort:       p.DefaultKVMPort,
		KVMSecure:     p.DefaultKVMSecure,
		WebCookie:     token,
		WebSecurePort: p.DefaultWebSecurePort,
		WebSecure:     p.DefaultWebSecure,
		SinglePort:    p.DefaultSinglePort,
		Raw:           map[string]string{},
	}
}

// Driver is the factory interface every board implementation provides.
// All methods must be safe to call on a zero-length-lived driver value;
// drivers are typically stateless singletons.
type Driver interface {
	// Profile returns the board's declarative description.
	Profile() Profile
	// NewKVMClient dials the board and returns a live console client
	// for cfg (from JNLP or a session token).
	NewKVMClient(cfg *jnlp.Config) (core.KVMClient, error)
	// NewFrameDecoder returns a fresh (stateful, if the codec is) video
	// decoder for the board's wire frame format.
	NewFrameDecoder() core.FrameDecoder
	// NewMediaBackend returns the virtual-media backend bound to a
	// validated session configuration.
	NewMediaBackend(cfg *jnlp.Config) core.MediaBackend
	// NewWebLogin returns the board web-UI login client for a host
	// (bare IP/hostname, host:port, or https:// URL).
	NewWebLogin(host string) core.WebLogin
	// DescribeControl renders a control message for logs, or "" if the
	// message is not worth describing.
	DescribeControl(h core.ControlEvent, body []byte) string
}

var (
	registryMu sync.RWMutex
	registry   = map[string]Driver{}
)

// Register installs a driver under its profile ID. It panics on
// duplicates — drivers register from init(), so a duplicate is a
// programming error.
func Register(d Driver) {
	id := d.Profile().ID
	if id == "" {
		panic("board: driver with empty profile ID")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registry[id]; dup {
		panic(fmt.Sprintf("board: duplicate registration for %q", id))
	}
	registry[id] = d
}

// Get returns the driver registered under id.
func Get(id string) (Driver, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	d, ok := registry[id]
	if !ok {
		return nil, fmt.Errorf("unknown board %q (available: %v)", id, List())
	}
	return d, nil
}

// List returns the registered board IDs, sorted.
func List() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	ids := make([]string, 0, len(registry))
	for id := range registry {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

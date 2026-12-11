package ami

import (
	"fmt"
	"sync"

	"javawsviewer/internal/boards/ami/vmedia"
	"javawsviewer/internal/core"
	"javawsviewer/internal/jnlp"
)

// mediaBackend is the AMI implementation of core.MediaBackend: it owns
// the IUSB CD-ROM/hard-disk/floppy sessions for one KVM connection.
type mediaBackend struct {
	cfg      *jnlp.Config
	mu       sync.Mutex
	sessions map[string]*vmedia.MediaSession
	info     map[string]core.MediaStatus
}

var _ core.MediaBackend = (*mediaBackend)(nil)

func newMediaBackend(cfg *jnlp.Config) *mediaBackend {
	return &mediaBackend{
		cfg:      cfg,
		sessions: make(map[string]*vmedia.MediaSession),
		info:     make(map[string]core.MediaStatus),
	}
}

func (m *mediaBackend) Mount(kind, path string, readOnly bool) error {
	var mt vmedia.MediaType
	switch kind {
	case "cdrom":
		mt = vmedia.MediaTypeCDROM
	case "hd":
		mt = vmedia.MediaTypeHarddisk
	case "fd":
		mt = vmedia.MediaTypeFloppy
	default:
		return fmt.Errorf("unknown media kind %q", kind)
	}

	m.mu.Lock()
	if _, ok := m.sessions[kind]; ok {
		m.mu.Unlock()
		return fmt.Errorf("%s already mounted", kind)
	}
	m.mu.Unlock()

	sess, err := vmedia.NewMediaSession(vmedia.MediaConfig{
		Type:       mt,
		ImagePath:  path,
		ReadOnly:   readOnly,
		DeviceNo:   0,
		TokenType:  m.cfg.KVMTokenType,
		Token:      m.cfg.KVMToken,
		Host:       m.cfg.Host,
		Port:       m.cfg.KVMPort,
		SecPort:    m.cfg.WebSecurePort,
		Secure:     m.cfg.KVMSecure,
		WebCookie:  m.cfg.WebCookie,
		SinglePort: m.cfg.SinglePort,
	})
	if err != nil {
		return err
	}
	if err := sess.Connect(); err != nil {
		return err
	}

	m.mu.Lock()
	m.sessions[kind] = sess
	m.info[kind] = core.MediaStatus{Kind: kind, Path: path, ReadOnly: readOnly}
	m.mu.Unlock()

	fmt.Printf("[media] %s mounted: %s (readOnly=%v)\n", kind, path, readOnly)
	go func() {
		_ = sess.Run()
		m.mu.Lock()
		delete(m.sessions, kind)
		delete(m.info, kind)
		m.mu.Unlock()
		fmt.Printf("[media] %s session ended\n", kind)
	}()
	return nil
}

func (m *mediaBackend) Eject(kind string) error {
	m.mu.Lock()
	sess, ok := m.sessions[kind]
	if ok {
		delete(m.sessions, kind)
		delete(m.info, kind)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%s not mounted", kind)
	}
	sess.Stop()
	_ = sess.Close()
	fmt.Printf("[media] %s ejected\n", kind)
	return nil
}

func (m *mediaBackend) EjectAll() {
	m.mu.Lock()
	sess := make([]*vmedia.MediaSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sess = append(sess, s)
	}
	m.sessions = make(map[string]*vmedia.MediaSession)
	m.info = make(map[string]core.MediaStatus)
	m.mu.Unlock()
	for _, s := range sess {
		s.Stop()
		_ = s.Close()
	}
}

func (m *mediaBackend) Status() []core.MediaStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]core.MediaStatus, 0, len(m.info))
	for _, st := range m.info {
		out = append(out, st)
	}
	return out
}

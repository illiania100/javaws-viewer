// Package jnlp parses AMI MegaRAC JViewer .jnlp launch descriptors.
package jnlp

import (
	"encoding/xml"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// JNLP is the subset of the JNLP document we care about.
type JNLP struct {
	Codebase string `xml:"codebase,attr"`
	Info     struct {
		Title  string `xml:"title"`
		Vendor string `xml:"vendor"`
	} `xml:"information"`
	App struct {
		Args []string `xml:"argument"`
	} `xml:"application-desc"`
}

// ArgNames maps Config fields to JNLP "-key" argument names. Boards
// differ in their launch-argument spelling; a board Profile supplies its
// own names, and empty fields fall back to DefaultArgNames.
type ArgNames struct {
	Host          string
	KVMToken      string
	KVMTokenType  string
	KVMPort       string
	KVMSecure     string
	WebCookie     string
	WebSecurePort string
	WebSecure     string
	SinglePort    string
}

// DefaultArgNames returns the historical AMI MegaRAC argument names.
func DefaultArgNames() ArgNames {
	return ArgNames{
		Host:          "hostname",
		KVMToken:      "kvmtoken",
		KVMTokenType:  "kvmtokentype",
		KVMPort:       "kvmport",
		KVMSecure:     "kvmsecure",
		WebCookie:     "webcookie",
		WebSecurePort: "websecureport",
		WebSecure:     "websecure",
		SinglePort:    "singleportenabled",
	}
}

func (a ArgNames) withDefaults() ArgNames {
	d := DefaultArgNames()
	if a.Host == "" {
		a.Host = d.Host
	}
	if a.KVMToken == "" {
		a.KVMToken = d.KVMToken
	}
	if a.KVMTokenType == "" {
		a.KVMTokenType = d.KVMTokenType
	}
	if a.KVMPort == "" {
		a.KVMPort = d.KVMPort
	}
	if a.KVMSecure == "" {
		a.KVMSecure = d.KVMSecure
	}
	if a.WebCookie == "" {
		a.WebCookie = d.WebCookie
	}
	if a.WebSecurePort == "" {
		a.WebSecurePort = d.WebSecurePort
	}
	if a.WebSecure == "" {
		a.WebSecure = d.WebSecure
	}
	if a.SinglePort == "" {
		a.SinglePort = d.SinglePort
	}
	return a
}

// Config is the launch configuration decoded from the JNLP arguments.
// It is the board-neutral superset of connect parameters; a board's
// transport picks the fields it understands.
type Config struct {
	Codebase string
	Title    string
	Vendor   string

	Host          string
	KVMToken      string
	KVMTokenType  int
	KVMPort       int
	KVMSecure     bool
	WebCookie     string
	WebSecurePort int
	WebSecure     bool
	SinglePort    bool

	// Raw keeps every "-key value" pair for reference.
	Raw map[string]string
}

// ParseFile reads and parses a .jnlp file into a Config using the
// default argument names.
func ParseFile(path string) (*Config, error) {
	return ParseFileWithArgs(path, DefaultArgNames())
}

// ParseFileWithArgs reads a .jnlp file using the given argument names.
func ParseFileWithArgs(path string, args ArgNames) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseWithArgs(data, args)
}

// Parse decodes a JNLP document using the default argument names.
func Parse(data []byte) (*Config, error) {
	return ParseWithArgs(data, DefaultArgNames())
}

// ParseWithArgs decodes a JNLP document using the given argument names
// (empty fields fall back to the defaults).
func ParseWithArgs(data []byte, names ArgNames) (*Config, error) {
	var doc JNLP
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("jnlp: parse xml: %w", err)
	}
	cfg := &Config{
		Codebase: doc.Codebase,
		Title:    strings.TrimSpace(doc.Info.Title),
		Vendor:   strings.TrimSpace(doc.Info.Vendor),
		KVMPort:  80,
		Raw:      map[string]string{},
	}
	args := doc.App.Args
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if !strings.HasPrefix(a, "-") {
			continue
		}
		key := strings.TrimPrefix(a, "-")
		val := ""
		if i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "-") {
			val = strings.TrimSpace(args[i+1])
			i++
		}
		cfg.Raw[strings.ToLower(key)] = val
	}
	cfg.applyRaw(names.withDefaults())
	return cfg, nil
}

func (c *Config) applyRaw(names ArgNames) {
	get := func(k string) string { return c.Raw[strings.ToLower(k)] }
	atoi := func(k string, def int) int {
		if v := get(k); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				return n
			}
		}
		return def
	}
	c.Host = get(names.Host)
	c.KVMToken = get(names.KVMToken)
	c.KVMTokenType = atoi(names.KVMTokenType, 0)
	c.KVMPort = atoi(names.KVMPort, 80)
	c.KVMSecure = atoi(names.KVMSecure, 0) == 1
	c.WebCookie = get(names.WebCookie)
	c.WebSecurePort = atoi(names.WebSecurePort, 443)
	c.WebSecure = atoi(names.WebSecure, 0) == 1
	c.SinglePort = atoi(names.SinglePort, 0) == 1
}

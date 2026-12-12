package main

import "testing"

func TestResolveListenAddr(t *testing.T) {
	tests := []struct {
		addr        string
		allowRemote bool
		want        string
	}{
		{"", false, ""},
		{"", true, ""},
		{":8080", false, "127.0.0.1:8080"},
		{":8080", true, ":8080"},
		{"0.0.0.0:8080", false, "127.0.0.1:8080"},
		{"0.0.0.0:8080", true, "0.0.0.0:8080"},
		{"[::]:8080", false, "127.0.0.1:8080"},
		{"[::]:8080", true, "[::]:8080"},
		{"8080", false, "127.0.0.1:8080"},
		{"8080", true, ":8080"},
		{"127.0.0.1:8080", false, "127.0.0.1:8080"},
		{"127.0.0.1:8080", true, "127.0.0.1:8080"},
		{"localhost:8080", false, "localhost:8080"},
		{"[::1]:8080", false, "[::1]:8080"},
		// An explicitly named non-loopback host is used as written.
		{"192.0.2.1:8080", false, "192.0.2.1:8080"},
		{"192.0.2.1:8080", true, "192.0.2.1:8080"},
		// Unparsable addresses pass through for the server to reject.
		{"nonsense", false, "nonsense"},
	}
	for _, tc := range tests {
		if got := resolveListenAddr(tc.addr, tc.allowRemote); got != tc.want {
			t.Errorf("resolveListenAddr(%q, %v) = %q, want %q", tc.addr, tc.allowRemote, got, tc.want)
		}
	}
}

func TestListenURL(t *testing.T) {
	// Wildcard (public) binds show this machine's IP; loopback shows
	// localhost. machineIP is injected so the test is network-independent.
	tests := []struct {
		addr      string
		tls       bool
		machineIP string
		want      string
	}{
		{":8080", false, "192.0.2.55", "http://192.0.2.55:8080/"},
		{"0.0.0.0:8080", false, "192.0.2.55", "http://192.0.2.55:8080/"},
		{"[::]:8080", true, "192.0.2.55", "https://192.0.2.55:8080/"},
		{":8080", false, "", "http://localhost:8080/"},
		{"127.0.0.1:8080", false, "192.0.2.55", "http://localhost:8080/"},
		{"localhost:8080", false, "192.0.2.55", "http://localhost:8080/"},
		{"[::1]:8080", true, "192.0.2.55", "https://localhost:8080/"},
		{"192.0.2.1:8080", false, "192.0.2.55", "http://192.0.2.1:8080/"},
		{"192.0.2.1:8080", true, "192.0.2.55", "https://192.0.2.1:8080/"},
	}
	for _, tc := range tests {
		if got := listenURLWithIP(tc.addr, tc.tls, tc.machineIP); got != tc.want {
			t.Errorf("listenURLWithIP(%q, %v, %q) = %q, want %q", tc.addr, tc.tls, tc.machineIP, got, tc.want)
		}
	}
}

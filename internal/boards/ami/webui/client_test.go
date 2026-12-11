package webui

import "testing"

func TestParseWebSessionSuccess(t *testing.T) {
	body := []byte(`
 WEBVAR_JSONVAR_WEB_SESSION =
 {
 WEBVAR_STRUCTNAME_WEB_SESSION :
 [
 { 'SESSION_COOKIE' : 'abcDEF123_sessiontoken','BMC_IP_ADDR' : '192.168.1.6','CSRFTOKEN' : 'csrfvalue42' },  {} ],
 HAPI_STATUS:0 };
`)
	cookie, csrf, hapi, hasHAPI := parseWebSession(body)
	if cookie != "abcDEF123_sessiontoken" {
		t.Errorf("cookie = %q", cookie)
	}
	if csrf != "csrfvalue42" {
		t.Errorf("csrf = %q", csrf)
	}
	if !hasHAPI || hapi != 0 {
		t.Errorf("hapi = %d hasHAPI=%v, want 0/true", hapi, hasHAPI)
	}
}

func TestParseWebSessionFailure(t *testing.T) {
	// Exact shape returned by the BMC for bad credentials (probed live).
	body := []byte(`
 WEBVAR_JSONVAR_WEB_SESSION =
 {
 WEBVAR_STRUCTNAME_WEB_SESSION :
 [
 { 'SESSION_COOKIE' : 'Failure_Login_IPMI_Then_LDAP_then_Active_Directory_Radius','BMC_IP_ADDR' : '192.168.1.6','CSRFTOKEN' : '192.168.1.3' },  {} ],
 HAPI_STATUS:-6 };
`)
	cookie, _, hapi, hasHAPI := parseWebSession(body)
	if cookie != "Failure_Login_IPMI_Then_LDAP_then_Active_Directory_Radius" {
		t.Errorf("cookie = %q", cookie)
	}
	if !hasHAPI || hapi != -6 {
		t.Errorf("hapi = %d hasHAPI=%v, want -6/true", hapi, hasHAPI)
	}
}

func TestEncodeSpecial(t *testing.T) {
	got := encodeSpecial("a+b&c#d%e f@g")
	want := "a%2Bb%26c%23d%25e f@g"
	if got != want {
		t.Errorf("encodeSpecial = %q, want %q", got, want)
	}
}

func TestNewClientNormalize(t *testing.T) {
	cases := map[string]string{
		"192.168.1.6":           "https://192.168.1.6:443",
		"192.168.1.6:8443":      "https://192.168.1.6:8443",
		"https://bmc.local/":    "https://bmc.local:443",
		"https://bmc.local:443": "https://bmc.local:443",
	}
	for host, want := range cases {
		if got := NewClient(host).base; got != want {
			t.Errorf("NewClient(%q).base = %q, want %q", host, got, want)
		}
	}
	if hp := NewClient("192.168.1.6").hostport; hp != "192.168.1.6:443" {
		t.Errorf("hostport = %q, want 192.168.1.6:443", hp)
	}
}

package valedit

import "testing"

func TestBech32PrefixFromValoper(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"cheqdvaloper1abc", "cheqd"},
		{"cosmosvaloper1xyz", "cosmos"},
		{"bad", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := Bech32PrefixFromValoper(c.in); got != c.want {
			t.Errorf("Bech32PrefixFromValoper(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestSafeRESTURL(t *testing.T) {
	if !SafeRESTURL("https://api.cheqd.net", false) {
		t.Error("public https should be ok")
	}
	if SafeRESTURL("http://127.0.0.1:1317", false) {
		t.Error("loopback should fail when !allowPrivate")
	}
	if !SafeRESTURL("http://127.0.0.1:1317", true) {
		t.Error("loopback should pass when allowPrivate")
	}
	if SafeRESTURL("ftp://x", true) {
		t.Error("ftp should fail")
	}
	if SafeRESTURL("https://user:pass@evil.com", true) {
		t.Error("userinfo should fail")
	}
}

package main

import "testing"

func TestNormalizeVMCrypto(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "normal": "", "bogus": "", "fast": "fast", " FAST ": "fast",
		"none": "none", "off": "none", "cleartext": "none",
	} {
		if got := normalizeVMCrypto(in); got != want {
			t.Errorf("normalizeVMCrypto(%q) = %q, want %q", in, got, want)
		}
	}
	p := profile{Host: "bmc", User: "admin", VMCrypto: "None"}
	p.normalize()
	if p.VMCrypto != "none" {
		t.Errorf("profile.normalize kept VMCrypto %q", p.VMCrypto)
	}
}

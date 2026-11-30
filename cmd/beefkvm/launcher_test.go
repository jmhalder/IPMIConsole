package main

import "testing"

func TestClassifyFailure(t *testing.T) {
	cases := map[string]string{
		"beefkvm: BMC connect: tlsdial: certificate pin mismatch\n expected a\n got b": "pin",
		"beefkvm: BMC connect: apcp: login failed: status 2":                           "auth",
		"beefkvm: BMC connect: dial tcp 10.0.0.1:2068: i/o timeout":                    "network",
		"beefkvm: BMC connect: dial tcp: lookup nope: no such host":                    "network",
		"something unexpected": "other",
	}
	for msg, kind := range cases {
		if got, _ := classifyFailure(msg); got != kind {
			t.Errorf("classifyFailure(%q) = %s, want %s", msg, got, kind)
		}
	}
}

func TestProfileNormalize(t *testing.T) {
	p := profile{Host: " 10.1.1.1 ", Port: 0, IPMIMode: "bogus"}
	p.normalize()
	if p.Host != "10.1.1.1" || p.Port != 2068 || p.IPMIMode != "same" || p.Name != "10.1.1.1" {
		t.Errorf("normalize: %+v", p)
	}
}

func TestSafeName(t *testing.T) {
	if got := safeName(`..\..\ipmi 1/x`); got != "ipmi_1_x" {
		t.Errorf("safeName = %q", got)
	}
}

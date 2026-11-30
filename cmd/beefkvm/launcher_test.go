package main

import "testing"

const sampleKVMJNLP = `<?xml version="1.0" encoding="UTF-8"?>
<jnlp codebase="https://bmc.example:443/" spec="1.0+">
 <application-desc main-class="com.avocent.kvm.client.Main">
   <argument>title=- bmc.example</argument>
   <argument>ip=bmc.example</argument>
   <argument>platform=ast2400</argument>
   <argument>user=admin</argument>
   <argument>passwd=p&amp;ss</argument>
   <argument>kmport=2068</argument>
 </application-desc>
</jnlp>`

const sampleVMJNLP = `<jnlp><application-desc main-class="com.avocent.vm.VirtualMedia">
   <argument>ip=10.0.0.9</argument>
   <argument>port=2069</argument>
   <argument>user=ops</argument>
   <argument>password=hunter2</argument>
 </application-desc></jnlp>`

func TestParseJNLP(t *testing.T) {
	got := parseJNLP(sampleKVMJNLP)
	want := map[string]string{"host": "bmc.example", "port": "2068", "user": "admin", "password": "p&ss", "name": "bmc.example"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("kvm %s = %q, want %q", k, got[k], v)
		}
	}
	got = parseJNLP(sampleVMJNLP)
	want = map[string]string{"host": "10.0.0.9", "port": "2069", "user": "ops", "password": "hunter2", "name": "10.0.0.9"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("vm %s = %q, want %q", k, got[k], v)
		}
	}
	if parseJNLP("<jnlp/>")["host"] != "" {
		t.Error("empty jnlp should yield no host")
	}
}

func TestClassifyFailure(t *testing.T) {
	cases := map[string]string{
		"beefkvm: BMC connect: tlsdial: certificate pin mismatch\n expected a\n got b": "pin",
		"beefkvm: BMC connect: apcp: login failed: status 2":                           "auth",
		"beefkvm: BMC connect: dial tcp 10.0.0.1:2068: i/o timeout":                    "network",
		"beefkvm: BMC connect: dial tcp: lookup nope: no such host":                    "network",
		"something unexpected":                                                         "other",
	}
	for msg, kind := range cases {
		if got, _ := classifyFailure(msg); got != kind {
			t.Errorf("classifyFailure(%q) = %s, want %s", msg, got, kind)
		}
	}
}

func TestProfileNormalize(t *testing.T) {
	p := profile{Host: " 10.1.1.1 ", Port: 0, Res: "huge", IPMIMode: "bogus"}
	p.normalize()
	if p.Host != "10.1.1.1" || p.Port != 2068 || p.Res != "1024x768" || p.IPMIMode != "same" || p.Name != "10.1.1.1" {
		t.Errorf("normalize: %+v", p)
	}
}

func TestSafeName(t *testing.T) {
	if got := safeName(`..\..\ipmi 1/x`); got != "ipmi_1_x" {
		t.Errorf("safeName = %q", got)
	}
}

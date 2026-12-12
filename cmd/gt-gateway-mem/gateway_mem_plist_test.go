package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"strings"
	"testing"
)

// TestGatewayMemPlistTemplate: the template names the gateway-mem label,
// program and log files, keeps the 60-second interval and drops all
// dolt-stats text (gt-au37x6).
func TestGatewayMemPlistTemplate(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../deploy/launchd/com.gastown.gateway-mem.plist")
	if err != nil {
		t.Fatalf("read the template: %v", err)
	}
	values := map[string]string{}
	var key, elem string
	dec := xml.NewDecoder(bytes.NewReader(data))
	for tok, err := dec.Token(); err != io.EOF; tok, err = dec.Token() {
		if err != nil {
			t.Fatalf("decode the template: %v", err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			elem = tok.Name.Local
			if elem == "key" {
				key = ""
			}
		case xml.CharData:
			if text := strings.TrimSpace(string(tok)); text != "" {
				if elem == "key" {
					key = text
				} else {
					values[key] = text
				}
			}
		}
	}
	for k, want := range map[string]string{"Label": "com.gastown.gateway-mem", "StartInterval": "60"} {
		if got := values[k]; got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if got := values["ProgramArguments"]; !strings.HasSuffix(got, "/.local/bin/gt-gateway-mem") {
		t.Errorf("ProgramArguments = %q, want a path ending /.local/bin/gt-gateway-mem", got)
	}
	for _, k := range []string{"StandardOutPath", "StandardErrorPath"} {
		if got := values[k]; !strings.HasSuffix(got, "/metrics/gateway-mem.err") {
			t.Errorf("%s = %q, want a path ending /metrics/gateway-mem.err", k, got)
		}
	}
	if strings.Contains(string(data), "dolt-stats") {
		t.Errorf("the template still carries dolt-stats text")
	}
}

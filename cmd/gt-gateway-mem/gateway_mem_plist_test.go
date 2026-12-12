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

// TestGatewayMemGuide: the guide the overseer installs the job from holds each
// install line, the failure-line form, the log file, both row components and
// the template it names, and that template is on disk (gt-gbf8u0).
func TestGatewayMemGuide(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../docs/guides/gateway-memory.md")
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}
	guide := string(data)
	phrases := map[string]string{
		"build line":    `go build -o ~/.local/bin/gt-gateway-mem ./cmd/gt-gateway-mem`,
		"sed copy line": `sed "s|/Users/__USER__|$HOME|g" deploy/launchd/com.gastown.gateway-mem.plist`,
		"plutil lint":   `plutil -lint`,
		"bootstrap":     `launchctl bootstrap gui/$(id -u)`,
		"failure line":  `gt-gateway-mem: <step>: <error>`,
		"log file":      `gateway-mem.err`,
		"gateway row":   `component == "gateway"`,
		"gateway-peak":  `component == "gateway-peak"`,
	}
	for name, phrase := range phrases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(guide, phrase) {
				t.Errorf("the guide does not hold the %s %q", name, phrase)
			}
		})
	}
	t.Run("template on disk", func(t *testing.T) {
		t.Parallel()
		const template = "deploy/launchd/com.gastown.gateway-mem.plist"
		if !strings.Contains(guide, template) {
			t.Errorf("the guide does not name the template %q", template)
		}
		if _, err := os.Stat("../../" + template); err != nil {
			t.Errorf("the template %s the guide names: %v", template, err)
		}
	})
}

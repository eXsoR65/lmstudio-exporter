package config

import (
	"bytes"
	"testing"
	"time"
)

func TestParseDefaults(t *testing.T) {
	var out bytes.Buffer
	cfg, err := Parse(nil, &out)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddress != ":9103" || cfg.PollInterval != 5*time.Second || cfg.LMSPath != "lms" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestRejectTooFastPoll(t *testing.T) {
	var out bytes.Buffer
	_, err := Parse([]string{"--lms.poll-interval=500ms"}, &out)
	if err == nil {
		t.Fatal("expected error")
	}
}

// Binding to one interface (the LAN address Prometheus scrapes) instead of
// all of them is the reason --web.listen-address exists.
func TestListenAddressFlag(t *testing.T) {
	var out bytes.Buffer
	cfg, err := Parse([]string{"--web.listen-address=192.168.1.20:9103"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddress != "192.168.1.20:9103" {
		t.Fatalf("ListenAddress = %q", cfg.ListenAddress)
	}
}

func TestRejectInvalidValues(t *testing.T) {
	for _, args := range [][]string{
		{"--web.telemetry-path=metrics"},
		{"--lms.command-timeout=0s"},
		{"--log.level=verbose"},
		{"--log.format=xml"},
		{"extra-positional"},
	} {
		var out bytes.Buffer
		if _, err := Parse(args, &out); err == nil {
			t.Errorf("Parse(%v) = nil error, want error", args)
		}
	}
}

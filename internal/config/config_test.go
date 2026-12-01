package config

import (
	"io"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	c, err := Load(nil, env(nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":8080" || c.TurnTimeout != 15*time.Second || !c.Rules.NeedSixToLeave || !c.OpenBrowser || c.Rules.MaxMissedTurns != 3 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestEnvOverridesDefaultAndFlagOverridesEnv(t *testing.T) {
	e := env(map[string]string{"LUDO_ADDR": ":9000", "LUDO_TURN_TIMEOUT": "30s", "LUDO_EXTRA_TURN_CAPTURE": "false"})
	c, err := Load([]string{"-turn-timeout", "5s"}, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":9000" || c.TurnTimeout != 5*time.Second || c.Rules.ExtraTurnCapture {
		t.Fatalf("unexpected config: %+v", c)
	}
}

func TestInvalidValues(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
	}{
		"bad duration env": {nil, map[string]string{"LUDO_TURN_TIMEOUT": "soon"}},
		"bad bool env":     {nil, map[string]string{"LUDO_NEED_SIX_TO_LEAVE": "maybe"}},
		"bad level":        {nil, map[string]string{"LUDO_LOG_LEVEL": "loud"}},
		"zero timeout":     {[]string{"-turn-timeout", "0s"}, nil},
		"zero missed":      {[]string{"-max-missed-turns", "0"}, nil},
		"unknown flag":     {[]string{"-nope"}, nil},
	} {
		if _, err := Load(tc.args, env(tc.env), io.Discard); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestPortEnvAndOrigins(t *testing.T) {
	c, err := Load(nil, env(map[string]string{"PORT": "9090", "LUDO_ALLOWED_ORIGINS": "play.example.com, ludo.example.com"}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":9090" || len(c.AllowedOrigins) != 2 || c.AllowedOrigins[1] != "ludo.example.com" {
		t.Fatalf("unexpected config: %+v", c)
	}
	c, _ = Load(nil, env(map[string]string{"PORT": "9090", "LUDO_ADDR": ":7000"}), io.Discard)
	if c.Addr != ":7000" {
		t.Fatalf("LUDO_ADDR must win over PORT, got %s", c.Addr)
	}
}

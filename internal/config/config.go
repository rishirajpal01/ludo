// Package config loads server settings. Every setting is a command-line flag
// with an environment-variable fallback (LUDO_*), using only the standard
// library. Flags win over the environment, which wins over the default.
package config

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rishirajpal01/ludo/internal/game"
)

type Config struct {
	Addr           string        // public HTTP + WebSocket listener
	AdminAddr      string        // pprof and expvar listener; empty disables it
	TurnTimeout    time.Duration // how long a player has to act
	MatchTimeout   time.Duration // safety cap on a whole match
	DrainTimeout   time.Duration // how long shutdown lets running matches finish
	LogLevel       slog.Level
	AllowedOrigins []string // extra browser origins allowed to open a WebSocket
	OpenBrowser    bool     // open two player tabs at startup (local runs)
	Rules          game.Config
}

// Load parses args (without the program name) and reads defaults from getenv.
func Load(args []string, getenv func(string) string, out io.Writer) (Config, error) {
	rules := game.DefaultConfig()
	c := Config{
		Addr:         ":8080",
		AdminAddr:    "127.0.0.1:6060",
		TurnTimeout:  15 * time.Second,
		MatchTimeout: 2 * time.Hour,
		DrainTimeout: 10 * time.Minute,
		LogLevel:     slog.LevelInfo,
		OpenBrowser:  true,
		Rules:        rules,
	}
	var envErr error
	env := func(key string) string { return getenv("LUDO_" + key) }
	str := func(key string, dst *string) {
		if v := env(key); v != "" {
			*dst = v
		}
	}
	dur := func(key string, dst *time.Duration) {
		if v := env(key); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil && envErr == nil {
				envErr = fmt.Errorf("LUDO_%s: %w", key, err)
			}
			*dst = d
		}
	}
	boolean := func(key string, dst *bool) {
		if v := env(key); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil && envErr == nil {
				envErr = fmt.Errorf("LUDO_%s: %w", key, err)
			}
			*dst = b
		}
	}
	if p := getenv("PORT"); p != "" { // set by many hosts, including container platforms
		c.Addr = ":" + p
	}
	str("ADDR", &c.Addr)
	var origins string
	str("ALLOWED_ORIGINS", &origins)
	str("ADMIN_ADDR", &c.AdminAddr)
	dur("TURN_TIMEOUT", &c.TurnTimeout)
	dur("MATCH_TIMEOUT", &c.MatchTimeout)
	dur("DRAIN_TIMEOUT", &c.DrainTimeout)
	boolean("OPEN_BROWSER", &c.OpenBrowser)
	boolean("NEED_SIX_TO_LEAVE", &c.Rules.NeedSixToLeave)
	boolean("EXTRA_TURN_CAPTURE", &c.Rules.ExtraTurnCapture)
	boolean("EXTRA_TURN_HOME", &c.Rules.ExtraTurnHome)
	if v := env("MAX_MISSED_TURNS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil && envErr == nil {
			envErr = fmt.Errorf("LUDO_MAX_MISSED_TURNS: %w", err)
		}
		c.Rules.MaxMissedTurns = n
	}
	if v := env("LOG_LEVEL"); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil && envErr == nil {
			envErr = fmt.Errorf("LUDO_LOG_LEVEL: %w", err)
		}
	}
	if envErr != nil {
		return Config{}, envErr
	}

	fs := flag.NewFlagSet("ludo", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&c.Addr, "addr", c.Addr, "public HTTP/WebSocket listen address (LUDO_ADDR)")
	fs.StringVar(&c.AdminAddr, "admin", c.AdminAddr, "pprof/expvar listen address, empty to disable (LUDO_ADMIN_ADDR)")
	fs.DurationVar(&c.TurnTimeout, "turn-timeout", c.TurnTimeout, "time a player has per action (LUDO_TURN_TIMEOUT)")
	fs.DurationVar(&c.MatchTimeout, "match-timeout", c.MatchTimeout, "safety cap on match length (LUDO_MATCH_TIMEOUT)")
	fs.DurationVar(&c.DrainTimeout, "drain-timeout", c.DrainTimeout, "max time to let matches finish on shutdown (LUDO_DRAIN_TIMEOUT)")
	fs.TextVar(&c.LogLevel, "log-level", &c.LogLevel, "debug, info, warn or error (LUDO_LOG_LEVEL)")
	fs.StringVar(&origins, "allowed-origins", origins, "comma-separated extra origins (hosts) allowed to connect, * for any (LUDO_ALLOWED_ORIGINS)")
	fs.BoolVar(&c.OpenBrowser, "open-browser", c.OpenBrowser, "open two browser tabs on start (LUDO_OPEN_BROWSER)")
	fs.BoolVar(&c.Rules.NeedSixToLeave, "need-six-to-leave", c.Rules.NeedSixToLeave, "token leaves the yard only on a 6 (LUDO_NEED_SIX_TO_LEAVE)")
	fs.BoolVar(&c.Rules.ExtraTurnCapture, "extra-turn-capture", c.Rules.ExtraTurnCapture, "capturing earns another roll (LUDO_EXTRA_TURN_CAPTURE)")
	fs.BoolVar(&c.Rules.ExtraTurnHome, "extra-turn-home", c.Rules.ExtraTurnHome, "reaching home earns another roll (LUDO_EXTRA_TURN_HOME)")
	fs.IntVar(&c.Rules.MaxMissedTurns, "max-missed-turns", c.Rules.MaxMissedTurns, "consecutive timeouts before forfeit (LUDO_MAX_MISSED_TURNS)")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	for _, o := range strings.Split(origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			c.AllowedOrigins = append(c.AllowedOrigins, o)
		}
	}
	return c, c.validate()
}

func (c Config) validate() error {
	switch {
	case c.Addr == "":
		return fmt.Errorf("addr must not be empty")
	case c.TurnTimeout <= 0 || c.MatchTimeout <= 0 || c.DrainTimeout <= 0:
		return fmt.Errorf("timeouts must be positive")
	case c.Rules.MaxMissedTurns < 1:
		return fmt.Errorf("max-missed-turns must be at least 1")
	}
	return nil
}

// FromOS is Load with the real environment.
func FromOS(args []string) (Config, error) { return Load(args, os.Getenv, os.Stderr) }

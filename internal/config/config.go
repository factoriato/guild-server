// Package config reads service settings from environment variables.
//
// Every setting has a documented default in deploy/compose/.env.example.
// Secrets have no defaults: Secret returns an error when the variable is
// missing, except in dev mode (GUILD_MODE=dev), where the caller may generate one.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// String returns the variable or def when it is unset or empty.
func String(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Int returns the variable parsed as an int, or def.
func Int(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// Duration returns the variable parsed with time.ParseDuration, or def.
func Duration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}

// Bool returns the variable parsed as a bool, or def.
func Bool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

// Secret returns a required secret.
func Secret(key string) (string, error) {
	v := os.Getenv(key)
	if v == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return v, nil
}

// DevMode reports whether GUILD_MODE=dev.
func DevMode() bool { return os.Getenv("GUILD_MODE") == "dev" }

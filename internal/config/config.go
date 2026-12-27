// Package config reads the settings of orc.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/BurntSushi/toml"
)

// Config contains all the settings. Load fills it completely.
type Config struct {
	Home           string        `toml:"-"`
	Addr           string        `toml:"addr"`
	TickInterval   time.Duration `toml:"tick_interval"`
	MaxConcurrency int           `toml:"max_concurrency"`
	IdleTimeout    time.Duration `toml:"idle_timeout"`
	Rex            struct {
		Bin            string        `toml:"bin"`
		Session        string        `toml:"session"`
		CommandTimeout time.Duration `toml:"command_timeout"`
	} `toml:"rex"`
	Worker struct {
		ClaudeCode struct {
			Bin                   string `toml:"bin"`
			DefaultPermissionMode string `toml:"default_permission_mode"`
		} `toml:"claude_code"`
	} `toml:"worker"`
}

// Load reads the defaults, then the config file, then the environment.
func Load() (Config, error) {
	var c Config
	c.Addr = "127.0.0.1:7433"
	c.TickInterval, c.MaxConcurrency, c.IdleTimeout = 5*time.Second, 2, 30*time.Minute
	c.Rex.Bin, c.Rex.Session, c.Rex.CommandTimeout = "rex", "orchestra", 10*time.Second
	c.Worker.ClaudeCode.Bin, c.Worker.ClaudeCode.DefaultPermissionMode = "claude", "manual"

	c.Home = os.Getenv("ORCHESTRA_HOME")
	if c.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return c, err
		}
		c.Home = filepath.Join(home, ".orchestra")
	}
	var err error
	if c.Home, err = filepath.Abs(c.Home); err != nil {
		return c, err
	}
	path := filepath.Join(c.Home, "config.toml")
	meta, err := toml.DecodeFile(path, &c)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return c, fmt.Errorf("%s: unknown key %q", path, unknown[0])
	}
	if addr := os.Getenv("ORCHESTRA_ADDR"); addr != "" {
		c.Addr = addr
	}
	return c, nil
}

// Validate checks the settings that the server uses.
func (c Config) Validate() error {
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return fmt.Errorf("addr: %w", err)
	}
	// The API has no authentication, thus only this machine can have access.
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("addr: %q is not a loopback address; orc has no authentication and must not be exposed", c.Addr)
	}
	if c.TickInterval <= 0 || c.IdleTimeout <= 0 || c.Rex.CommandTimeout <= 0 {
		return errors.New("tick_interval, idle_timeout and command_timeout must be more than zero")
	}
	if c.MaxConcurrency < 1 {
		return errors.New("max_concurrency must be 1 or more")
	}
	return nil
}

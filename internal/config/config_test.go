package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ORCHESTRA_HOME", home)
	t.Setenv("ORCHESTRA_ADDR", "")
	c, err := Load()
	if err != nil || c.Addr != "127.0.0.1:7433" || c.TickInterval != 5*time.Second || c.Validate() != nil {
		t.Fatalf("defaults %+v, err %v", c, err)
	}
	file := filepath.Join(home, "config.toml")
	os.WriteFile(file, []byte("addr = \"127.0.0.1:1\"\ntick_interval = \"2s\"\n[worker.claude_code]\nbin = \"cc\"\n"), 0o644)
	t.Setenv("ORCHESTRA_ADDR", "127.0.0.1:2")
	c, err = Load()
	if err != nil || c.Addr != "127.0.0.1:2" || c.TickInterval != 2*time.Second || c.Worker.ClaudeCode.Bin != "cc" || c.Rex.Bin != "rex" {
		t.Errorf("config %+v, err %v", c, err)
	}
	os.WriteFile(file, []byte("adress = \"x\"\n"), 0o644)
	if _, err := Load(); err == nil {
		t.Error("accepted an unknown key")
	}
}

func TestOnlyLoopback(t *testing.T) {
	c := Config{TickInterval: 1, IdleTimeout: 1, MaxConcurrency: 1}
	c.Rex.CommandTimeout = 1
	for addr, ok := range map[string]bool{"127.0.0.1:1": true, "[::1]:1": true, "localhost:1": true, ":1": false, "0.0.0.0:1": false, "192.168.1.2:1": false, "x": false} {
		c.Addr = addr
		if (c.Validate() == nil) != ok {
			t.Errorf("%s: %v", addr, c.Validate())
		}
	}
}

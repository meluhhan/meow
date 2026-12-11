package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseConfigRequiresTokenOffLoopback(t *testing.T) {
	tests := []struct {
		name    string
		addr    string
		token   string
		wantErr bool
	}{
		{name: "loopback without token", addr: "127.0.0.1:8080"},
		{name: "localhost without token", addr: "localhost:8080"},
		{name: "ipv6 loopback without token", addr: "[::1]:8080"},
		{name: "all interfaces without token", addr: ":8080", wantErr: true},
		{name: "lan address without token", addr: "192.168.1.5:8080", wantErr: true},
		{name: "all interfaces with token", addr: "0.0.0.0:8080", token: "t"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(key string) string {
				if key == tokenEnv {
					return tc.token
				}
				return ""
			}
			_, err := parseConfig([]string{"-addr", tc.addr}, getenv)
			if (err != nil) != tc.wantErr {
				t.Errorf("parseConfig(addr %q) error = %v, wantErr %v", tc.addr, err, tc.wantErr)
			}
		})
	}
}

func TestParseConfigTokenFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, perm os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), perm); err != nil {
			t.Fatal(err)
		}
		// WriteFile honours the umask; set the mode explicitly.
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := write("good", "  secret-token\n", 0o600)

	tests := []struct {
		name      string
		file      string
		env       string
		wantToken string
		wantErr   string
	}{
		{name: "token read and trimmed", file: good, wantToken: "secret-token"},
		{name: "env wins over file", file: good, env: "from-env", wantToken: "from-env"},
		{name: "readable by others", file: write("open", "secret", 0o644), wantErr: "has mode 0644"},
		{name: "missing file", file: filepath.Join(dir, "nope"), wantErr: "no such file"},
		{name: "empty file", file: write("empty", " \n", 0o600), wantErr: "is empty"},
		{name: "directory", file: dir, wantErr: "not a regular file"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(key string) string {
				if key == tokenEnv {
					return tc.env
				}
				return ""
			}
			cfg, err := parseConfig([]string{"-token-file", tc.file}, getenv)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseConfig error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseConfig: %v", err)
			}
			if cfg.token != tc.wantToken {
				t.Errorf("token = %q, want %q", cfg.token, tc.wantToken)
			}
		})
	}
}

func TestParseConfigDefaultsToOTLPPortOnLoopback(t *testing.T) {
	cfg, err := parseConfig(nil, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.addr != "127.0.0.1:4318" {
		t.Errorf("default addr = %q, want 127.0.0.1:4318", cfg.addr)
	}
}

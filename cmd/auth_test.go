package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuthLogout_LockNotFound(t *testing.T) {
	if dir := os.Getenv("MF_TEST_LOGOUT_DIR"); dir != "" {
		t.Setenv("MF_CONFIG_DIR", dir)
		rootCmd.SetArgs([]string{"auth", "logout"})
		Execute()
		return
	}

	dir := t.TempDir()
	token := filepath.Join(dir, "token.json")
	if err := os.WriteFile(token, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing", "lock"), token+".lock"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAuthLogout_LockNotFound$")
	cmd.Env = []string{"MF_TEST_LOGOUT_DIR=" + dir, "GORACE=atexit_sleep_ms=0"}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "acquiring token lock") || strings.Contains(string(out), "Logged out") {
		t.Errorf("logout with a broken lock returned %v, output %q", err, out)
	}
	if data, err := os.ReadFile(token); err != nil || string(data) != "{}" {
		t.Error("logout without a lock changed the token")
	}
}

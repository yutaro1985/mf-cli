package cmd

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuthLogout_LockNotFound(t *testing.T) {
	const child = "mf-test-logout"
	target := filepath.Join("missing", "lock")
	if flag.Arg(0) == child {
		if link, err := os.Readlink("token.json.lock"); err != nil || link != target {
			t.Fatal("missing logout test fixture")
		}
		t.Setenv("MF_CONFIG_DIR", ".")
		rootCmd.SetArgs([]string{"auth", "logout"})
		Execute()
		return
	}

	dir := t.TempDir()
	token := filepath.Join(dir, "token.json")
	if err := os.WriteFile(token, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, token+".lock"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAuthLogout_LockNotFound$", "--", child)
	cmd.Dir = dir
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0"}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "acquiring token lock") || strings.Contains(string(out), "Logged out") {
		t.Errorf("logout with a broken lock returned %v, output %q", err, out)
	}
	if data, err := os.ReadFile(token); err != nil || string(data) != "{}" {
		t.Error("logout without a lock changed the token")
	}
}

func TestAuthLogout_IgnoresInheritedTestDir(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token.json")
	if err := os.WriteFile(token, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAuthLogout_LockNotFound$")
	cmd.Dir = dir
	cmd.Env = []string{"MF_TEST_LOGOUT_DIR=" + dir, "GORACE=atexit_sleep_ms=0"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("logout test failed: %v: %s", err, out)
	}
	if data, err := os.ReadFile(token); err != nil || string(data) != "unrelated" {
		t.Error("inherited MF_TEST_LOGOUT_DIR caused a token change")
	}
}

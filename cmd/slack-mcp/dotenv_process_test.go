package main

// Process-level checks for where .env is read (ADR-014, amended
// 2026-12-07). The test binary re-executes itself as the server (see
// TestMain in stdio_test.go), in no-auth mode against temporary XDG
// directories, so no Slack call and no real config is involved.

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dotEnvServer is a re-executed server started in dir, with its own
// temporary XDG directories.
type dotEnvServer struct {
	cmd       *exec.Cmd
	stdin     *os.File
	stdout    *bufio.Reader
	stderr    *bytes.Buffer
	configDir string // $XDG_CONFIG_HOME/slack-mcp
	logPath   string
}

// startServerInDir starts the server with dir as its working directory.
// Keys named in drop are removed from the inherited environment, so a
// test about a key in .env is not masked by the same key in the
// developer's shell. configDotEnv, when non-empty, becomes the
// server's own .env before it starts.
func startServerInDir(t *testing.T, dir, configDotEnv string, drop ...string) *dotEnvServer {
	t.Helper()
	home := t.TempDir()
	s := &dotEnvServer{
		stderr:    &bytes.Buffer{},
		configDir: filepath.Join(home, ".config", "slack-mcp"),
		logPath:   filepath.Join(home, ".local", "state", "slack-mcp", "slack-mcp.log"),
	}
	if configDotEnv != "" {
		if err := os.MkdirAll(s.configDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.configDir, ".env"), []byte(configDotEnv), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		keep := true
		for _, d := range drop {
			if key == d {
				keep = false
			}
		}
		if keep {
			env = append(env, kv)
		}
	}
	env = append(env,
		asServer+"=1",
		"HOME="+home,
		"XDG_CONFIG_HOME="+home+"/.config",
		"XDG_DATA_HOME="+home+"/.local/share",
		"XDG_STATE_HOME="+home+"/.local/state",
		"SLACK_MCP_LOG_FILE=",
		"SLACK_MCP_XOXC_TOKEN=",
		"SLACK_MCP_XOXD_TOKEN=",
		"SLACK_MCP_IDLE_TIMEOUT=",
		"SLACK_MCP_DEPLOYMENT=local",
	)

	s.cmd = exec.Command(os.Args[0])
	s.cmd.Dir = dir
	s.cmd.Env = env
	s.cmd.Stderr = s.stderr

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s.cmd.Stdin = inR
	s.cmd.Stdout = outW
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	inR.Close()
	outW.Close()
	s.stdin = inW
	s.stdout = bufio.NewReader(outR)
	t.Cleanup(func() {
		inW.Close()
		outR.Close()
		if s.cmd.ProcessState == nil {
			s.cmd.Process.Kill()
			s.cmd.Wait()
		}
	})
	return s
}

// The case that broke Claude Code: started from a project root whose .env
// holds the project's own keys, the server must still answer initialize,
// note the ignored file in its log, and print nothing about it on stderr.
func TestServerStartsBesideUnrelatedDotEnv(t *testing.T) {
	keys := []string{"ATLASSIAN_API_TOKEN", "ATLASSIAN_EMAIL", "GC_CLOUD_ID", "GC_SITE_URL", "SHORTCUT_API_TOKEN"}
	project := t.TempDir()
	var body strings.Builder
	for _, k := range keys {
		body.WriteString(k + "=unrelated-project-value\n")
	}
	if err := os.WriteFile(filepath.Join(project, ".env"), []byte(body.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	s := startServerInDir(t, project, "", keys...)
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}` + "\n"
	if _, err := s.stdin.WriteString(initialize); err != nil {
		t.Fatal(err)
	}

	line := make(chan string, 1)
	go func() {
		l, _ := s.stdout.ReadString('\n')
		line <- l
	}()
	select {
	case l := <-line:
		if !strings.Contains(l, `"id":1`) || !strings.Contains(l, `"result"`) || !strings.Contains(l, `"serverInfo"`) {
			t.Fatalf("initialize response = %q (stderr %q), want a result with serverInfo", l, s.stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("no initialize response (stderr %q)", s.stderr.String())
	}

	s.stdin.Close()
	exitWithin(t, s.cmd, 10*time.Second)

	if strings.Contains(s.stderr.String(), ".env") {
		t.Errorf("stderr mentions .env: %q", s.stderr.String())
	}
	logText, err := os.ReadFile(s.logPath)
	if err != nil {
		t.Fatal(err)
	}
	// The server reports its working directory as the OS resolves it
	// (/private/var for /var on macOS).
	resolved, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logText), "Ignoring "+filepath.Join(resolved, ".env")+": slack-mcp reads .env only from "+filepath.Join(s.configDir, ".env")) {
		t.Errorf("log does not note the ignored .env:\n%s", logText)
	}
	for _, leaked := range []string{"unrelated-project-value", "ATLASSIAN", "SHORTCUT"} {
		if strings.Contains(string(logText), leaked) || strings.Contains(s.stderr.String(), leaked) {
			t.Errorf("the ignored .env's content (%q) reached the log or stderr", leaked)
		}
	}
}

// The server's own .env keeps the allowlist: a disallowed key there still
// refuses startup, naming the key and the file, wherever the server starts.
func TestServerRefusesDisallowedKeyInOwnDotEnv(t *testing.T) {
	s := startServerInDir(t, t.TempDir(), "SLACK_MCP_PROXY=http://127.0.0.1:9\n", "SLACK_MCP_PROXY")

	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("server exited with %v, want status 1", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server started with a disallowed key in its own .env")
	}

	stderr := s.stderr.String()
	for _, want := range []string{`"SLACK_MCP_PROXY"`, filepath.Join(s.configDir, ".env"), "may only set"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not mention %q", stderr, want)
		}
	}
}

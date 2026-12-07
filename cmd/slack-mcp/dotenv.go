package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/joho/godotenv"

	"github.com/aaronsb/slack-mcp/pkg/paths"
)

// dotEnvPath is the only .env the server and the CLI subcommands read:
// beside config.json in the config directory (ADR-014, amended
// 2026-12-07). XDG_CONFIG_HOME comes only from the client environment,
// since .env cannot set it. A .env in the working directory belongs to
// whichever project the client started the server in, and is never read.
func dotEnvPath() string {
	return filepath.Join(paths.ConfigDir(), ".env")
}

// strayDotEnv reports a .env in the working directory that is not the
// one at configPath, so startup can log that it was ignored. It only
// stats the file and never opens it.
func strayDotEnv(configPath string) (string, bool) {
	wd, err := os.Getwd()
	if err != nil {
		return "", false
	}
	local := filepath.Join(wd, ".env")
	localInfo, err := os.Stat(local)
	if err != nil {
		return "", false
	}
	if configInfo, err := os.Stat(configPath); err == nil && os.SameFile(localInfo, configInfo) {
		return "", false
	}
	return local, true
}

// dotEnvAllowed lists the only keys a .env file may set. Every other
// setting comes from the environment the MCP client provides (ADR-014).
// A new setting stays off this list unless it has no security effect.
var dotEnvAllowed = map[string]bool{
	"SLACK_MCP_PERSONALITY": true,
	"SLACK_MCP_NO_BROWSER":  true,
}

// loadDotEnv applies the .env file at path under the allowlist. A key the
// environment already sets is left alone, as before. An allowlisted key is
// set when absent. Any other key absent from the environment is an error
// naming it, and nothing is set. A missing file is not an error; a file
// that does not parse is.
func loadDotEnv(path string, lookup func(string) (string, bool), setenv func(string, string) error) error {
	vars, err := godotenv.Read(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		// A file-system error names only the path. A parse error from
		// godotenv quotes the file's text, so it is replaced by a fixed
		// message to keep values out of stderr and the log.
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return fmt.Errorf("%s: %w", path, err)
		}
		return fmt.Errorf("%s does not parse; fix or remove it", path)
	}

	var refused []string
	for key := range vars {
		if _, set := lookup(key); set || dotEnvAllowed[key] {
			continue
		}
		refused = append(refused, fmt.Sprintf("%q", key))
	}
	if len(refused) > 0 {
		sort.Strings(refused)
		return fmt.Errorf("%s sets %s; .env may only set: SLACK_MCP_PERSONALITY, SLACK_MCP_NO_BROWSER; set other settings in your MCP client config",
			path, strings.Join(refused, ", "))
	}

	for key, value := range vars {
		if _, set := lookup(key); set {
			continue
		}
		if err := setenv(key, value); err != nil {
			return fmt.Errorf("%s: set %s: %w", path, key, err)
		}
	}
	return nil
}

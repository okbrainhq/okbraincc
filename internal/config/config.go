// Package config resolves launch options and the on-disk state shared by the
// menu bar application and the standalone backend. No global store singletons.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type Config struct {
	Home, Resources, StateDir, Env string
	Mock                           bool
	Get                            func(key string) any
	Set                            func(key string, value any) error
}

// Resolve does not read preferences or create directories. The local-ai CLI
// uses only its own settings and must never start GUI services or schedulers.
func Resolve(args []string, executable, sourceDir string) (Config, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return Config{}, fmt.Errorf("HOME must be an absolute directory")
	}
	resources := filepath.Join(sourceDir, "scripts", "deploy")
	var bundleEnv string
	macOS := filepath.Dir(executable)
	contents := filepath.Dir(macOS)
	if filepath.Base(macOS) == "MacOS" && filepath.Base(contents) == "Contents" {
		// Never fall back to scripts in the current directory for an installed app.
		resources = filepath.Join(contents, "Resources")
		info, err := readPlist(filepath.Join(contents, "Info.plist"))
		if err != nil {
			return Config{}, err
		}
		bundleEnv, _ = info["AppEnvironment"].(string)
		if bundleEnv != "dev" && bundleEnv != "prod" {
			return Config{}, fmt.Errorf("invalid AppEnvironment in Info.plist")
		}
	} else if !filepath.IsAbs(resources) {
		return Config{}, fmt.Errorf("cannot locate unbundled scripts; build without -trimpath")
	}
	env := environment(args, os.Getenv("OKBRAINCC_ENV"), bundleEnv)
	state := "OkBrainCC"
	if env == "dev" {
		state += "-dev"
	}
	return Config{
		Home: home, Resources: resources, Env: env,
		StateDir: filepath.Join(home, "Library", "Application Support", state),
		Mock:     slices.Contains(args, "--mock-backups") || os.Getenv("OKBRAINCC_BACKUP_MOCK") == "1",
	}, nil
}

func environment(args []string, env, bundleEnv string) string {
	if slices.Contains(args, "--dev") {
		return "dev"
	}
	if slices.Contains(args, "--prod") {
		return "prod"
	}
	for _, value := range []string{env, bundleEnv} {
		switch strings.ToLower(value) {
		case "development", "dev":
			return "dev"
		case "production", "prod":
			return "prod"
		}
	}
	return "prod"
}

func (c Config) AppName() string {
	if c.Env == "dev" {
		return "OkBrainCC Dev"
	}
	return "OkBrainCC"
}

func (c Config) Port(args []string) (int, error) {
	raw := os.Getenv("OKBRAINCC_PORT")
	if raw == "" {
		raw = "4771"
		if c.Env == "dev" {
			raw = "4772"
		}
	}
	if i := slices.Index(args, "--port"); i >= 0 {
		if i+1 == len(args) {
			return 0, fmt.Errorf("missing value for --port")
		}
		raw = args[i+1]
	} else {
		for _, arg := range args {
			if value, ok := strings.CutPrefix(arg, "--port="); ok {
				raw = value
				break
			}
		}
	}
	port, err := strconv.ParseUint(raw, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("Invalid port: %s", raw)
	}
	return int(port), nil
}

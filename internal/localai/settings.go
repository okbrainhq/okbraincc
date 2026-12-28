// Package localai manages the private MLX runtime and its Local AI API.
package localai

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"okbraincc/internal/config"
)

const (
	defaultBindIP  = "127.0.0.1"
	defaultModel   = "qwen3:0.6b"
	modelRepo      = "mlx-community/Qwen3-0.6B-4bit"
	networkWarning = "Anyone who can reach this address can use the API. There is no authentication or HTTPS; prompts and responses are sent in cleartext. Use only on a trusted network. Do not expose it to the internet."
)

type settings struct {
	BindIP    string  `json:"bindIP"`
	Port      string  `json:"port"`
	ModelID   string  `json:"modelID"`
	ModelPath *string `json:"modelPath,omitempty"`
}

type endpoint struct {
	ip       string
	port     int
	loopback bool
}

func (e endpoint) authority() string {
	host := e.ip
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return host + ":" + strconv.Itoa(e.port)
}

func (e endpoint) baseURL() string { return "http://" + e.authority() + "/v1" }

func (s settings) endpoint() (endpoint, error) {
	port, err := strconv.Atoi(s.Port)
	if err != nil || port < 1 || port > 65535 {
		return endpoint{}, errors.New("Enter a port between 1 and 65535.")
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(s.BindIP))
	if err != nil || ip.Zone() != "" || ip.Is4In6() || ip.IsUnspecified() || ip.IsMulticast() ||
		(ip.Is6() && ip.IsLinkLocalUnicast()) || ip.String() == "255.255.255.255" {
		return endpoint{}, errors.New("Enter a specific IPv4 or unscoped IPv6 bind IP. Wildcards, hostnames and link-local IPv6 addresses are not supported.")
	}
	return endpoint{ip.String(), port, ip.IsLoopback()}, nil
}

type localAI struct {
	root, home, resources, curl string
	mock, supportsMLX           bool
}

func local(c config.Config) localAI {
	root := filepath.Join(c.StateDir, "LocalAI")
	if override := os.Getenv("OKBRAINCC_LOCAL_AI_HOME"); override != "" {
		if abs, err := filepath.Abs(override); err == nil {
			root = abs
		}
	}
	return localAI{curl: "/usr/bin/curl", root: root, home: c.Home,
		resources: filepath.Join(c.Resources, "LocalAI"), mock: c.Mock,
		supportsMLX: runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"}
}

func (l localAI) settingsPath() string { return filepath.Join(l.root, "settings.json") }

func (l localAI) python() string { return filepath.Join(l.root, "venv/bin/python") }

func (l localAI) model() string { return filepath.Join(l.root, "models/qwen3-0.6b-4bit") }

func (l localAI) expand(path string) string {
	if path == "~" {
		return l.home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(l.home, path[2:])
	}
	return path
}

func (l localAI) modelPath(path string) string {
	path = l.expand(path)
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

func (l localAI) load() (settings, error) {
	cfg := settings{BindIP: defaultBindIP, Port: "11535", ModelID: defaultModel}
	if l.mock {
		return cfg, nil
	}
	b, err := os.ReadFile(l.settingsPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return settings{}, err
	}
	if err == nil {
		// Legacy settings omit bindIP. A present null, wrong type, or unreadable file
		// must not silently substitute a default endpoint.
		var obj map[string]any
		if err := json.Unmarshal(b, &obj); err != nil {
			return settings{}, err
		}
		for k, dest := range map[string]*string{"bindIP": &cfg.BindIP, "port": &cfg.Port, "modelID": &cfg.ModelID} {
			value, ok := obj[k]
			if k == "bindIP" && !ok {
				continue
			}
			text, ok := value.(string)
			if !ok {
				return settings{}, errors.New("Missing or invalid " + k + ".")
			}
			*dest = text
		}
		if obj["modelPath"] != nil {
			path, ok := obj["modelPath"].(string)
			if !ok {
				return settings{}, errors.New("Invalid modelPath.")
			}
			cfg.ModelPath = &path
		}
	}
	if cfg.ModelPath == nil {
		path := l.model()
		if _, err := os.Stat(filepath.Join(path, ".okbraincc-download-complete")); err == nil {
			cfg.ModelPath = &path
		}
	}
	return cfg, nil
}

func (l localAI) prepareRoot() error {
	if err := os.MkdirAll(l.root, 0700); err != nil {
		return err
	}
	return os.Chmod(l.root, 0700)
}

func (l localAI) save(cfg settings) error {
	if l.mock {
		return nil
	}
	if err := l.prepareRoot(); err != nil {
		return err
	}
	f, err := os.CreateTemp(l.root, ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(cfg)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), l.settingsPath())
}

// Package clients manages the two Node-based clients of the control center.
package clients

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"okbraincc/internal/config"
)

const missingNode = "Install Node.js 20+ before continuing."

type definition struct {
	key, name, noun, repo, source string
	settingsKey, enabledKey       string
	install, work, entry, log     string
}

func definitions(c config.Config) (definition, definition) {
	suffix := ""
	if c.Env == "dev" {
		suffix = "-dev"
	}
	proxy := filepath.Join(c.Home, "okproxy"+suffix)
	sw := filepath.Join(c.Home, "okrun-switch"+suffix)
	return definition{
		key: "okproxy", name: "OKProxy", noun: "client", repo: "https://github.com/okbrainhq/okproxy",
		settingsKey: "okproxy.client.settings.v2", enabledKey: "okproxy.client.enabled",
		install: proxy, work: filepath.Join(proxy, "apps/client"), entry: filepath.Join(proxy, "apps/client/index.js"),
		log: filepath.Join(c.Home, ".okproxy"+suffix, "logs/client.log"),
	}, definition{
		key: "localSwitch", name: "OKRun Local Switch", noun: "switch", repo: "https://github.com/okbrainhq/okrun.git",
		source:      "https://github.com/okbrainhq/okrun/tree/main/web-switch",
		settingsKey: "okrun.localSwitch.settings.v1", enabledKey: "okrun.localSwitch.enabled",
		install: sw, work: filepath.Join(sw, "web-switch"), entry: filepath.Join(sw, "web-switch/src/index.js"),
		log: filepath.Join(c.Home, ".okrun-switch"+suffix, "logs/local-switch.log"),
	}
}

func (d definition) proxy() bool { return d.key == "okproxy" }

func (d definition) paths() map[string]any {
	p := map[string]any{"repoURL": d.repo, "installPath": d.install, "logPath": d.log}
	if d.source != "" {
		p["sourceURL"] = d.source
	}
	return p
}

// Keep the stored Codable data separate from derived fields sent to the UI.
type settings interface {
	patch(map[string]any) settings
	fields() map[string]any
	missing() []string
	arguments(home string) (args, env []string, err error)
}

type proxySettings struct {
	Server    string `json:"serverHost"`
	Target    string `json:"targetHost"`
	Multipath bool   `json:"multipathEnabled"`
	Cert      string `json:"clientCertPath"`
	Key       string `json:"clientKeyPath"`
	CA        string `json:"caCertPath"`
}

type switchSettings struct {
	Host       string `json:"host"`
	Port       string `json:"port"`
	StatusPort string `json:"statusPort"`
}

func (d definition) decode(data []byte) settings {
	if d.proxy() {
		// Earlier v2 snapshots omit multipathEnabled. Decode over defaults so
		// that an explicit false remains false, unlike an absent or null value.
		defaults := proxySettings{Target: "localhost:3000", Multipath: true}
		p := defaults
		if json.Unmarshal(data, &p) == nil {
			return p
		}
		return defaults
	}
	var sw struct{ Host, Port, StatusPort *string }
	if json.Unmarshal(data, &sw) == nil && sw.Host != nil && sw.Port != nil && sw.StatusPort != nil {
		return switchSettings{*sw.Host, *sw.Port, *sw.StatusPort}
	}
	return switchSettings{"127.0.0.1", "9444", "8080"}
}

func updateString(v any, dst *string) {
	if x, ok := v.(string); ok {
		*dst = x
	}
}

func (p proxySettings) patch(m map[string]any) settings {
	updateString(m["serverHost"], &p.Server)
	updateString(m["targetHost"], &p.Target)
	updateString(m["clientCertPath"], &p.Cert)
	updateString(m["clientKeyPath"], &p.Key)
	updateString(m["caCertPath"], &p.CA)
	if x, ok := m["multipathEnabled"].(bool); ok {
		p.Multipath = x
	}
	return p
}

func (p proxySettings) fields() map[string]any {
	return map[string]any{"serverHost": p.Server, "targetHost": p.Target, "multipathEnabled": p.Multipath, "clientCertPath": p.Cert, "clientKeyPath": p.Key, "caCertPath": p.CA}
}

func (p proxySettings) missing() []string {
	names := []string{}
	for _, field := range []struct{ value, label string }{{p.Server, "server host"}, {p.Target, "target host"}, {p.Cert, "client certificate"}, {p.Key, "client private key"}, {p.CA, "CA certificate"}} {
		if strings.TrimSpace(field.value) == "" {
			names = append(names, field.label)
		}
	}
	return names
}

func (p proxySettings) arguments(home string) ([]string, []string, error) {
	paths := []string{p.Cert, p.Key, p.CA}
	for i, path := range paths {
		path = strings.TrimSpace(path)
		if path == "~" || strings.HasPrefix(path, "~/") {
			path = filepath.Join(home, path[1:])
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("Required file was not found: %s.", path)
		}
		paths[i] = path
	}
	var args []string
	if p.Multipath {
		args = append(args, "--multipath")
	}
	return append(args, "--server", strings.TrimSpace(p.Server), "--target", strings.TrimSpace(p.Target), "--cert", paths[0], "--key", paths[1], "--ca", paths[2]), nil, nil
}

func (s switchSettings) patch(m map[string]any) settings {
	updateString(m["host"], &s.Host)
	updateString(m["port"], &s.Port)
	updateString(m["statusPort"], &s.StatusPort)
	return s
}

func (s switchSettings) fields() map[string]any {
	return map[string]any{"host": s.Host, "port": s.Port, "statusPort": s.StatusPort}
}

func validPort(value string) bool {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	return err == nil && n >= 1 && n <= 65535
}

func (s switchSettings) missing() []string {
	names := []string{}
	if strings.TrimSpace(s.Host) == "" {
		names = append(names, "host")
	}
	if !validPort(s.Port) {
		names = append(names, "port (1-65535)")
	}
	if !validPort(s.StatusPort) {
		names = append(names, "status port (1-65535)")
	}
	return names
}

func (s switchSettings) arguments(string) ([]string, []string, error) {
	host, port, status := strings.TrimSpace(s.Host), strings.TrimSpace(s.Port), strings.TrimSpace(s.StatusPort)
	return []string{"--host", host, "--tls-enabled", "false", "--local-port", port, "--status-port", status}, []string{"OKRUN_SWITCH_TLS_ENABLED=false", "OKRUN_SWITCH_HOST=" + host, "OKRUN_SWITCH_LOCAL_PORT=" + port, "OKRUN_SWITCH_STATUS_PORT=" + status}, nil
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func (d definition) installed() bool {
	return exists(filepath.Join(d.install, ".git")) && exists(d.entry)
}

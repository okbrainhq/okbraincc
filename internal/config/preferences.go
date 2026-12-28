package config

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// OpenPreferences must succeed before starting *any* scheduled operations.
// Read the Swift defaults domain without changing it or talking to cfprefsd
// (which can ignore HOME). Only Go overrides go in the private plist. Holding
// a lock for the lifetime of the backend prevents a second scheduler/writer,
// even if it was started with a different --port.
func (c *Config) OpenPreferences() (release func(), err error) {
	var mu sync.RWMutex
	legacy, changes := map[string]any{}, map[string]any{}
	file := filepath.Join(c.StateDir, "Preferences.plist")
	release = func() {}
	if !c.Mock {
		if err := os.MkdirAll(c.StateDir, 0700); err != nil {
			return nil, err
		}
		lock, err := os.OpenFile(filepath.Join(c.StateDir, "backend.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			lock.Close()
			return nil, fmt.Errorf("cannot lock %s state (another instance running?): %w", c.Env, err)
		}
		release = func() { lock.Close() }
		domain := "com.okbraincc.app"
		if c.Env == "dev" {
			domain += ".dev"
		}
		legacy, err = loadDefaults(filepath.Join(c.Home, "Library", "Preferences", domain+".plist"))
		if err == nil {
			changes, err = loadDefaults(file)
		}
		if err != nil {
			release()
			return nil, err
		}
	}
	c.Get = func(key string) any {
		mu.RLock()
		defer mu.RUnlock()
		v, found := changes[key]
		if !found {
			v = legacy[key]
		}
		return clone(v)
	}
	c.Set = func(key string, value any) error {
		mu.Lock()
		defer mu.Unlock()
		next := maps.Clone(changes)
		next[key] = clone(value)
		if !c.Mock {
			if err := writeDefaults(file, next); err != nil {
				return err
			}
		}
		changes = next
		return nil
	}
	return release, nil
}

func clone(v any) any {
	if b, ok := v.([]byte); ok {
		return bytes.Clone(b)
	}
	return v
}

func loadDefaults(file string) (map[string]any, error) {
	if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	values, err := readPlist(file)
	if err != nil {
		return nil, fmt.Errorf("cannot read preferences %s: %w", file, err)
	}
	return values, nil
}

// Preserve the distinction between NSData, NSString, NSDate, NSNumber and
// Boolean. In particular, plutil's JSON conversion loses types or fails for
// dates and binary Data (the proxy, switch and maintenance settings blobs).
type property struct {
	XMLName xml.Name
	Text    string `xml:",chardata"`
}
type dictionary struct {
	Items []property `xml:",any"`
}
type plist struct {
	XMLName xml.Name    `xml:"plist"`
	Version string      `xml:"version,attr"`
	Dict    *dictionary `xml:"dict"`
}

func readPlist(file string) (map[string]any, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(data, []byte("bplist")) {
		cmd := exec.Command("/usr/bin/plutil", "-convert", "xml1", "-o", "-", "--", "-")
		cmd.Stdin = bytes.NewReader(data)
		data, err = cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("binary plist conversion: %w", err)
		}
	}
	var doc plist
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Dict == nil || len(doc.Dict.Items)%2 != 0 {
		return nil, errors.New("invalid plist dictionary")
	}
	out := map[string]any{}
	for items := doc.Dict.Items; len(items) > 0; items = items[2:] {
		if items[0].XMLName.Local != "key" {
			return nil, errors.New("missing plist key")
		}
		k, val := items[0].Text, items[1]
		switch val.XMLName.Local {
		case "true", "false":
			out[k] = val.XMLName.Local == "true"
		case "string":
			out[k] = val.Text
		case "integer":
			out[k], err = strconv.Atoi(val.Text)
		case "data":
			out[k], err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(val.Text), ""))
		case "date":
			out[k], err = time.Parse(time.RFC3339Nano, val.Text)
		default: // Unrelated AppKit settings can contain arrays/dictionaries.
		}
		if err != nil {
			return nil, fmt.Errorf("invalid %s: %w", k, err)
		}
		// Never interpret a disabled schedule or autorun flag as missing.
		if strings.HasPrefix(k, "backupAgent.scheduleEnabled.") || k == "dbMaintenance.scheduleEnabled" || k == "okrunAutorunEnabled" {
			switch out[k] {
			case true, 1, "1", "true", "YES":
				out[k] = true
			case false, 0, "0", "false", "NO":
				out[k] = false
			default:
				return nil, fmt.Errorf("invalid boolean for %s", k)
			}
		}
	}
	return out, nil
}

func writeDefaults(path string, values map[string]any) error {
	doc := plist{Version: "1.0", Dict: &dictionary{}}
	add := func(name, text string) {
		doc.Dict.Items = append(doc.Dict.Items, property{xml.Name{Local: name}, text})
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		add("key", k)
		switch v := values[k].(type) {
		case bool:
			add(strconv.FormatBool(v), "")
		case int:
			add("integer", strconv.Itoa(v))
		case []byte:
			add("data", base64.StdEncoding.EncodeToString(v))
		case time.Time:
			add("date", v.UTC().Format(time.RFC3339))
		case string:
			add("string", v)
		default:
			return fmt.Errorf("unsupported preference type %T for %s", v, k)
		}
	}
	data, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".preferences-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(append([]byte(xml.Header), data...)); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

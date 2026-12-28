package config

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func isolated(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"OKBRAINCC_ENV", "OKBRAINCC_BACKUP_MOCK", "OKBRAINCC_PORT"} {
		t.Setenv(k, "")
	}
	return home
}

func TestOptions(t *testing.T) {
	home := isolated(t)
	if environment([]string{"--prod"}, "development", "dev") != "prod" || environment(nil, "development", "prod") != "dev" || environment(nil, "unknown", "dev") != "dev" || environment(nil, "", "") != "prod" {
		t.Fatal("environment precedence")
	}
	for _, env := range []string{"dev", "prod"} {
		contents := filepath.Join(home, env+" Application.app", "Contents")
		if err := os.MkdirAll(contents, 0700); err != nil {
			t.Fatal(err)
		}
		plist := "<plist><dict><key>AppEnvironment</key><string>" + env + "</string></dict></plist>"
		if err := os.WriteFile(filepath.Join(contents, "Info.plist"), []byte(plist), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Resolve(nil, filepath.Join(contents, "MacOS", "okbrainccd"), "")
		if err != nil {
			t.Fatal(err)
		}
		if c.Env != env || c.Resources != filepath.Join(contents, "Resources") {
			t.Fatal(c)
		}
		port, err := c.Port(nil)
		if err != nil || port != map[string]int{"dev": 4772, "prod": 4771}[env] {
			t.Fatal(port, err)
		}
	}
	c, err := Resolve([]string{"--dev"}, "/tmp/unbundled", home)
	if err != nil || c.Resources != filepath.Join(home, "scripts", "deploy") || c.StateDir != filepath.Join(home, "Library", "Application Support", "OkBrainCC-dev") {
		t.Fatal(c, err)
	}
	t.Setenv("OKBRAINCC_PORT", "4000")
	for _, tc := range []struct {
		args []string
		want int
	}{{nil, 4000}, {[]string{"--port=0"}, 0}, {[]string{"--port", "65535"}, 65535}} {
		if port, err := c.Port(tc.args); err != nil || port != tc.want {
			t.Fatalf("%v: %v %v", tc.args, port, err)
		}
	}
	for _, args := range [][]string{{"--port", "65536"}, {"--port=-1"}, {"--port"}, {"--port="}} {
		if _, err := c.Port(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

const swiftFixture = `<?xml version="1.0"?><plist version="1.0"><dict>
<key>unrelated</key><dict><key>nested</key><array><integer>1</integer></array></dict>
<key>okrunAppPath</key><string>/Fake &amp; Mock/VM.app</string>
<key>okrunAutorunEnabled</key><false/>
<key>backupAgent.scheduleEnabled.prodbox</key><false/>
<key>backupAgent.scheduleEnabled.prodboxSandbox</key><integer>0</integer>
<key>backupAgent.scheduleIntervalMinutes.prodbox</key><integer>720</integer>
<key>dbMaintenance.scheduleEnabled</key><false/>
<key>dbMaintenance.lastAutomaticAttemptDate</key><date>2026-01-02T03:04:05Z</date>
<key>okproxy.client.settings.v2</key><data>
    eyJrIjoxfQ==
</data></dict></plist>`

func TestSwiftDefaultsCompatibility(t *testing.T) {
	for _, format := range []string{"xml", "binary"} {
		t.Run(format, func(t *testing.T) {
			home := isolated(t)
			prefs := filepath.Join(home, "Library", "Preferences", "com.okbraincc.app.plist")
			if err := os.MkdirAll(filepath.Dir(prefs), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(prefs, []byte(swiftFixture), 0600); err != nil {
				t.Fatal(err)
			}
			if format == "binary" {
				if runtime.GOOS != "darwin" {
					t.Skip("requires macOS plutil")
				}
				if b, err := exec.Command("/usr/bin/plutil", "-convert", "binary1", "--", prefs).CombinedOutput(); err != nil {
					t.Fatal(err, string(b))
				}
			}
			before, err := os.ReadFile(prefs)
			if err != nil {
				t.Fatal(err)
			}
			c, err := Resolve(nil, "/tmp/raw", home)
			if err != nil {
				t.Fatal(err)
			}
			close, err := c.OpenPreferences()
			if err != nil {
				t.Fatal(err)
			}
			ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			want := map[string]any{"okrunAppPath": "/Fake & Mock/VM.app", "okrunAutorunEnabled": false, "dbMaintenance.scheduleEnabled": false, "backupAgent.scheduleEnabled.prodbox": false, "backupAgent.scheduleEnabled.prodboxSandbox": false, "backupAgent.scheduleIntervalMinutes.prodbox": 720, "dbMaintenance.lastAutomaticAttemptDate": ts, "okproxy.client.settings.v2": []byte(`{"k":1}`)}
			check := func() {
				for key, value := range want {
					if v := c.Get(key); !reflect.DeepEqual(v, value) {
						t.Fatalf("%s: got %#v want %#v", key, v, value)
					}
				}
			}
			check()
			c.Get("okproxy.client.settings.v2").([]byte)[0] = 0
			check()
			for key, value := range map[string]any{"okrunAppPath": "/New/VM.app", "dbMaintenance.retentionDays": 15, "dbMaintenance.lastAutomaticAttemptDate": ts.Add(time.Hour), "dbMaintenance.safety.v2": []byte{0, 0xfe, 0xff}, "backupAgent.scheduleEnabled.prodbox": false} {
				if err := c.Set(key, value); err != nil {
					t.Fatal(err)
				}
				want[key] = value
			}
			if _, err := c.OpenPreferences(); err == nil {
				t.Fatal("concurrent scheduler allowed")
			}
			close()
			after, err := os.ReadFile(prefs)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("legacy domain modified")
			}
			close, err = c.OpenPreferences()
			if err != nil {
				t.Fatal(err)
			}
			defer close()
			check()
			file := filepath.Join(c.StateDir, "Preferences.plist")
			if stat, err := os.Stat(file); err != nil || stat.Mode().Perm() != 0600 {
				t.Fatal(stat, err)
			}
			if runtime.GOOS == "darwin" {
				if b, err := exec.Command("/usr/bin/plutil", "-lint", "--", file).CombinedOutput(); err != nil {
					t.Fatal(err, string(b))
				}
			}
			dev, err := Resolve([]string{"--dev"}, "/tmp/raw", home)
			if err != nil {
				t.Fatal(err)
			}
			end, err := dev.OpenPreferences()
			if err != nil {
				t.Fatal(err)
			}
			defer end()
			if dev.Get("dbMaintenance.scheduleEnabled") != nil || dev.Get("okrunAppPath") != nil {
				t.Fatal("preferences leaked to dev")
			}
		})
	}
}

func TestUnreadableDefaultsAndMock(t *testing.T) {
	home := isolated(t)
	c, err := Resolve(nil, "/tmp/raw", home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(c.StateDir, "Preferences.plist")
	for _, bad := range []string{"bad", `<plist><dict><key>dbMaintenance.scheduleEnabled</key><string>unknown</string></dict></plist>`} {
		if err := os.WriteFile(file, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.OpenPreferences(); err == nil {
			t.Fatal("unreadable defaults silently reset")
		}
	}
	c.Mock = true
	end, err := c.OpenPreferences()
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	if err := c.Set("test", true); err != nil || c.Get("test") != true {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); bytes.Contains(b, []byte("test")) {
		t.Fatal("mock wrote preferences")
	}
}

package clients

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type node struct{ path, version string }

func (n node) usable() bool {
	major, _, _ := strings.Cut(strings.TrimPrefix(n.version, "v"), ".")
	v, err := strconv.Atoi(major)
	return err == nil && v >= 20
}

func (n node) state(name string) map[string]any {
	var path, version any
	kind, title, message := "missing", "Node.js Missing", "Node.js 20+ is required before configuring "+name+"."
	if n.version != "" {
		path, version = n.path, n.version
		if n.usable() {
			kind, title, message = "available", "Node.js Ready", "Using "+n.version+" at "+n.path
		} else {
			kind, title, message = "unsupported", "Node.js Update Required", fmt.Sprintf("Found %s at %s. %s requires Node.js 20+.", n.version, n.path, name)
		}
	}
	return map[string]any{"state": kind, "isUsable": n.usable(), "path": path, "version": version, "title": title, "message": message}
}

// Keep draining even if a broken executable floods stdout.
type versionOutput struct{ data bytes.Buffer }

func (b *versionOutput) Write(p []byte) (int, error) {
	n := len(p)
	b.data.Write(p[:min(n, 4096-b.data.Len())])
	return n, nil
}

func (c commands) detect(ctx context.Context) node {
	path := c.lookup("node")
	if path == "" {
		return node{}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var b versionOutput
	if err := c.run(ctx, &b, c.home, path, "-v"); err != nil {
		return node{}
	}
	version, _, _ := strings.Cut(strings.TrimSpace(b.data.String()), "\n")
	if version == "" {
		return node{}
	}
	return node{path, strings.TrimSpace(version)}
}

const nodeBase = "https://nodejs.org/dist/"

type distribution struct{ client *http.Client }

func (dist distribution) fetch(ctx context.Context, resource string, dst io.Writer, maxBytes int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, nodeBase+resource, nil)
	if err != nil {
		return err
	}
	res, err := dist.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Node.js download failed: HTTP %d", res.StatusCode)
	}
	n, err := io.Copy(dst, io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if n > maxBytes {
		return errors.New("Node.js download too large")
	}
	return nil
}

func (dist distribution) resolve(ctx context.Context, arch string, out io.Writer) (string, error) {
	var index, listing bytes.Buffer
	var releases []struct {
		Version string
		LTS     any
	}
	var target string
	if dist.fetch(ctx, "index.json", &index, 8<<20) == nil && json.Unmarshal(index.Bytes(), &releases) == nil {
		major := regexp.MustCompile(`^v[0-9]+`)
		for _, r := range releases {
			if lts, ok := r.LTS.(string); ok && lts != "" {
				target = major.FindString(r.Version)
				break
			}
		}
	}
	if target == "" {
		target = "v22"
		fmt.Fprintln(out, "Could not detect latest LTS. Falling back to Node.js v22.x")
	} else {
		fmt.Fprintf(out, "Latest LTS detected: Node.js %s.x\n", target)
	}
	if err := dist.fetch(ctx, "latest-"+target+".x/", &listing, 1<<20); err != nil {
		return "", err
	}
	match := regexp.MustCompile(`node-(` + target + `\.[0-9]+\.[0-9]+)-` + arch + `\.tar\.gz`).FindStringSubmatch(listing.String())
	if match == nil {
		return "", fmt.Errorf("Could not resolve the latest Node.js %s.x download.", target)
	}
	return match[1], nil
}

func (dist distribution) download(ctx context.Context, dir, version, arch string, out io.Writer) (string, error) {
	name := "node-" + version + "-" + arch + ".tar.gz"
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(out, "Downloading Node.js %s for %s...\n", version, arch)
	hash := sha256.New()
	err = dist.fetch(ctx, version+"/"+name, io.MultiWriter(file, hash), 256<<20)
	closeErr := file.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	var sums bytes.Buffer
	if err := dist.fetch(ctx, version+"/SHASUMS256.txt", &sums, 1<<20); err != nil {
		return "", err
	}
	fmt.Fprintln(out, "Verifying SHA256 checksum...")
	for _, line := range strings.Split(sums.String(), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[1] == name && f[0] == fmt.Sprintf("%x", hash.Sum(nil)) {
			return path, nil
		}
	}
	return "", errors.New("SHA256 checksum verification failed.")
}

func (c commands) installNode(ctx context.Context, dist distribution, force bool, out io.Writer) error {
	local := filepath.Join(c.home, ".local")
	if n := c.detect(ctx); n.path == filepath.Join(local, "bin/node") {
		if !force && n.usable() {
			fmt.Fprintf(out, "Node.js is already installed: %s at %s\n", n.version, n.path)
			return nil
		}
		if force {
			fmt.Fprintf(out, "Updating Node.js from %s at %s...\n", n.version, n.path)
		}
	}
	arch := map[string]string{"arm64": "darwin-arm64", "amd64": "darwin-x64"}[runtime.GOARCH]
	if arch == "" || runtime.GOOS != "darwin" {
		return fmt.Errorf("Unsupported architecture: %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	version, err := dist.resolve(ctx, arch, out)
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp("", "okbraincc-node-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	archive, err := dist.download(ctx, temp, version, arch, out)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintln(out, "Installing Node.js into $HOME/.local...")
	if err := os.MkdirAll(local, 0755); err != nil {
		return err
	}
	// Extract first; a failed download or tar invocation must not erase Node.
	stage, err := os.MkdirTemp(local, ".node-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := c.run(ctx, out, stage, "/usr/bin/tar", "-xz", "--strip-components=1", "-f", archive); err != nil {
		return err
	}
	if !exists(filepath.Join(stage, "bin/node")) || !exists(filepath.Join(stage, "bin/npm")) {
		return errors.New("Node.js installation failed.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Replace only Node-owned entries in the shared local prefix.
	for _, rel := range []string{"include/node", "lib/node", "lib/node_modules/npm", "lib/node_modules/corepack", "share/doc/node", "share/man/man1/node.1", "bin/corepack", "bin/npm", "bin/npx", "bin/node"} {
		src, dst := filepath.Join(stage, rel), filepath.Join(local, rel)
		if _, err := os.Lstat(src); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		// Never delete an existing tool before its replacement is ready.
		// Rename regular files/symlinks atomically; directories require a swap.
		old, err := os.Lstat(dst)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if old == nil || !old.IsDir() {
			if err := os.Rename(src, dst); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(rel, "bin/") {
			return fmt.Errorf("Refusing to replace directory %s", dst)
		}
		saved := filepath.Join(stage, "previous", rel)
		if err := os.MkdirAll(filepath.Dir(saved), 0700); err != nil {
			return err
		}
		if err := os.Rename(dst, saved); err != nil {
			return err
		}
		if err := os.Rename(src, dst); err != nil {
			return errors.Join(err, os.Rename(saved, dst))
		}
	}
	fmt.Fprint(out, "Node.js installed successfully: ")
	if err := c.run(ctx, out, local, filepath.Join(local, "bin/node"), "-v"); err != nil {
		return err
	}
	fmt.Fprint(out, "npm version: ")
	return c.run(ctx, out, local, filepath.Join(local, "bin/npm"), "-v")
}

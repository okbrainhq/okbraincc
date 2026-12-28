package backup

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	localDisk   = "local"
	okDisk      = "okdisk"
	defaultPort = "8773"
)

// A path is decoded exactly once. A DAV href can provide a child name, never
// an endpoint, arbitrary relative path or local filename.
type diskURL struct{ host, path string }

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var allDigits = regexp.MustCompile(`^[0-9]+$`)
var escapedOctet = regexp.MustCompile(`%[a-fA-F0-9]{2}`)

func safeSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 255 || !utf8.ValidString(s) || strings.ContainsAny(s, `/\`) {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\ufffe' || r == '\uffff'
	}) == -1
}

func safeDAVPath(u *url.URL) bool {
	if u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") || len(u.Path) > 4096 {
		return false
	}
	if u.Path == "" || u.Path == "/" {
		return true
	}
	if !strings.HasPrefix(u.Path, "/") {
		return false
	}
	for _, part := range strings.Split(strings.TrimSuffix(u.Path[1:], "/"), "/") {
		if !safeSegment(part) || escapedOctet.MatchString(part) {
			return false
		}
	}
	return true
}

func parseDiskURL(raw string) (diskURL, error) {
	invalid := errors.New("Enter an OkDisk URL like okdisk://host[:port]/Share/folder, without credentials, query or fragment.")
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != okDisk || strings.ContainsAny(raw, "?#") || !safeDAVPath(u) || strings.HasSuffix(u.Host, ":") {
		return diskURL{}, invalid
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		switch {
		case ip.Is4() && !strings.ContainsAny(u.Host, "[]"):
			host = ip.String()
		case ip.Is6() && ip.Zone() == "" && strings.HasPrefix(u.Host, "["):
			host = "[" + ip.String() + "]"
		default:
			return diskURL{}, invalid
		}
	} else {
		if len(host) > 253 || strings.ContainsAny(u.Host, "[]") {
			return diskURL{}, invalid
		}
		labels := strings.Split(host, ".")
		numeric := true
		for _, label := range labels {
			if !dnsLabel.MatchString(label) {
				return diskURL{}, invalid
			}
			if !allDigits.MatchString(label) {
				numeric = false
			}
		}
		if numeric {
			return diskURL{}, invalid
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return diskURL{}, invalid
		}
		if port = strconv.Itoa(int(n)); port != defaultPort {
			host += ":" + port
		}
	}
	return diskURL{host, strings.TrimSuffix(u.Path, "/")}, nil
}

func (d diskURL) String() string {
	if d.host == "" {
		return ""
	}
	return (&url.URL{Scheme: okDisk, Host: d.host, Path: d.path}).String()
}

func (d diskURL) parent() diskURL {
	if d.path == "" {
		return diskURL{}
	}
	i := strings.LastIndexByte(d.path, '/')
	if i < 0 {
		return diskURL{}
	}
	return diskURL{d.host, d.path[:i]}
}

func (d diskURL) child(name string) diskURL { return diskURL{d.host, d.path + "/" + name} }

func (d diskURL) endpoint(collection bool) url.URL {
	u := url.URL{Scheme: "http", Host: d.host, Path: d.path}
	if u.Port() == "" {
		u.Host += ":" + defaultPort
	}
	if u.Path == "" {
		u.Path = "/"
	} else if collection && !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u
}

func (d diskURL) isValidFolder() bool { return d.host != "" && d.path != "" }

type destination struct {
	kind   string
	folder diskURL
}

// Mirror the two trusted directory names used by definitions(), not the
// machine-specific absolute home directory.
func (d definition) namespace() (string, string) {
	return filepath.Base(filepath.Dir(d.root)), filepath.Base(d.root)
}

func (d destination) systemURL(def definition) diskURL {
	if d.kind != okDisk || !d.folder.isValidFolder() {
		return diskURL{}
	}
	parent, sys := def.namespace()
	return d.folder.child(parent).child(sys)
}

func (d destination) runsURL(def definition) diskURL {
	sys := d.systemURL(def)
	if sys.host == "" {
		return diskURL{}
	}
	return sys.child("runs")
}

func (b *system) effectivePath() string {
	if b.dest.kind != okDisk {
		return b.root
	}
	return b.dest.systemURL(b.definition).String()
}

func (d destination) updated(body map[string]any) (destination, error) {
	if value, ok := body["storageType"]; ok {
		kind, ok := value.(string)
		if !ok || (kind != localDisk && kind != okDisk) {
			return d, errors.New("Storage must be local or okdisk.")
		}
		d.kind = kind
	}
	if d.kind == "" {
		d.kind = localDisk
	}
	if d.kind == localDisk {
		return destination{kind: localDisk}, nil
	}
	if value, ok := body["okDiskURL"]; ok {
		raw, ok := value.(string)
		if !ok {
			return d, errors.New("OkDisk URL must be a string.")
		}
		folder, err := parseDiskURL(raw)
		if err != nil {
			return d, err
		}
		d.folder = folder
	}
	if !d.folder.isValidFolder() {
		return d, errors.New("Select an OkDisk share or folder first.")
	}
	return d, nil
}

func (s *Service) browse(r *http.Request) (int, map[string]any) {
	body := object(r)
	if body == nil {
		return apiError(400, "Invalid JSON body.")
	}
	raw, _ := body["url"].(string)
	d, err := parseDiskURL(raw)
	if err != nil {
		return apiError(400, err.Error())
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed || s.ctx.Err() != nil {
		return apiError(503, "Backup service is closed.")
	}
	var children []davEntry
	if s.cfg.Mock {
		var names []string
		switch strings.Count(d.path, "/") {
		case 0:
			names = []string{"Backups", "Shared"}
		case 1:
			names = []string{"CC Backup", "Snapshots"}
		}
		for _, name := range names {
			children = append(children, davEntry{name: name, directory: true})
		}
	} else {
		// The control server has a 10 second response deadline. Browse is not a
		// background run: cancel on either client disconnect or service close.
		ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
		defer cancel()
		stop := context.AfterFunc(s.ctx, cancel)
		defer stop()
		children, err = s.dav.list(ctx, d)
		if err != nil {
			return apiError(502, "Cannot browse OkDisk: "+err.Error())
		}
	}
	folders := []map[string]string{}
	for _, e := range children {
		if e.directory {
			folders = append(folders, map[string]string{"name": e.name, "url": d.child(e.name).String()})
		}
	}
	return 200, map[string]any{
		"url":        d.String(),
		"parentURL":  d.parent().String(),
		"folders":    folders,
		"selectable": d.path != "",
	}
}

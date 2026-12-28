package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDAVServer implements a thread-safe in-memory WebDAV server matching
// OKDisk's HTTP/1.1 WebDAV contract (PROPFIND Depth 0/1, MKCOL, PUT with
// If-None-Match:*, SHA-256 ETag, HEAD, GET, DELETE) plus fault injection hooks.
type fakeDAVServer struct {
	mu          sync.Mutex
	dirs        map[string]bool
	files       map[string][]byte
	shares      map[string]bool
	srv         *httptest.Server
	beforeHook  func(w http.ResponseWriter, r *http.Request) bool
	extraHrefs  map[string][]string
	putStatus   int
	headBadSize map[string]int64
	headBadETag map[string]string
	getBadETag  map[string]string
	truncateGet map[string]bool
	deleteFail  map[string]bool
	requests    []string
}

func newFakeDAVServer(t *testing.T, shares ...string) *fakeDAVServer {
	t.Helper()
	f := &fakeDAVServer{
		dirs:        map[string]bool{"/": true},
		files:       map[string][]byte{},
		shares:      map[string]bool{},
		extraHrefs:  map[string][]string{},
		putStatus:   http.StatusCreated,
		headBadSize: map[string]int64{},
		headBadETag: map[string]string{},
		getBadETag:  map[string]string{},
		truncateGet: map[string]bool{},
		deleteFail:  map[string]bool{},
	}
	for _, s := range shares {
		p := "/" + strings.Trim(s, "/")
		f.dirs[p] = true
		f.shares[p] = true
	}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDAVServer) hostPort() string {
	u, _ := url.Parse(f.srv.URL)
	return u.Host
}

func (f *fakeDAVServer) okDiskURL(p string) string {
	u := url.URL{Scheme: okDisk, Host: f.hostPort(), Path: p}
	return u.String()
}

func (f *fakeDAVServer) mkdir(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	clean := cleanFakePath(p)
	cur := ""
	for _, seg := range strings.Split(strings.TrimPrefix(clean, "/"), "/") {
		if seg == "" {
			continue
		}
		cur += "/" + seg
		f.dirs[cur] = true
	}
}

func (f *fakeDAVServer) put(p string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	clean := cleanFakePath(p)
	if dir := path.Dir(clean); dir != "/" {
		cur := ""
		for _, seg := range strings.Split(strings.TrimPrefix(dir, "/"), "/") {
			if seg == "" {
				continue
			}
			cur += "/" + seg
			f.dirs[cur] = true
		}
	}
	f.files[clean] = bytes.Clone(data)
}

func (f *fakeDAVServer) hasFile(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.files[cleanFakePath(p)]
	return ok
}

func (f *fakeDAVServer) fileBytes(p string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.files[cleanFakePath(p)]
	return bytes.Clone(b), ok
}

func (f *fakeDAVServer) hasDir(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dirs[cleanFakePath(p)]
}

func cleanFakePath(p string) string {
	if p == "" || p == "/" {
		return "/"
	}
	return "/" + strings.Trim(p, "/")
}

func sha256ETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func encodeHrefPath(p string, isDir bool) string {
	if p == "/" {
		return "/"
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	out := "/" + strings.Join(parts, "/")
	if isDir {
		out += "/"
	}
	return out
}

func (f *fakeDAVServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	hook := f.beforeHook
	f.mu.Unlock()
	if hook != nil && hook(w, r) {
		return
	}
	p := cleanFakePath(r.URL.Path)
	switch r.Method {
	case "PROPFIND":
		f.handlePropfind(w, r, p)
	case "MKCOL":
		f.handleMkcol(w, r, p)
	case http.MethodPut:
		f.handlePut(w, r, p)
	case http.MethodHead, http.MethodGet:
		f.handleGetHead(w, r, p)
	case http.MethodDelete:
		f.handleDelete(w, r, p)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeDAVServer) handlePropfind(w http.ResponseWriter, r *http.Request, p string) {
	depth := r.Header.Get("Depth")
	if depth != "0" && depth != "1" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<D:error xmlns:D="DAV:"><D:propfind-finite-depth/></D:error>`))
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	isDir := f.dirs[p]
	data, isFile := f.files[p]
	if !isDir && !isFile {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
	writeResp := func(href string, dir bool, content []byte) {
		buf.WriteString(`<D:response><D:href>`)
		_ = xml.EscapeText(&buf, []byte(href))
		buf.WriteString(`</D:href><D:propstat><D:prop>`)
		if dir {
			buf.WriteString(`<D:resourcetype><D:collection/></D:resourcetype>`)
		} else {
			buf.WriteString(`<D:resourcetype/>`)
			buf.WriteString(`<D:getcontentlength>` + strconv.Itoa(len(content)) + `</D:getcontentlength>`)
			buf.WriteString(`<D:getetag>` + sha256ETag(content) + `</D:getetag>`)
		}
		buf.WriteString(`</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`)
	}
	writeResp(encodeHrefPath(p, isDir), isDir, data)
	if depth == "1" && isDir {
		prefix := p + "/"
		if p == "/" {
			prefix = "/"
		}
		for dp := range f.dirs {
			if dp == p || !strings.HasPrefix(dp, prefix) {
				continue
			}
			rem := dp[len(prefix):]
			if !strings.Contains(rem, "/") {
				writeResp(encodeHrefPath(dp, true), true, nil)
			}
		}
		for fp, fb := range f.files {
			if !strings.HasPrefix(fp, prefix) {
				continue
			}
			rem := fp[len(prefix):]
			if !strings.Contains(rem, "/") {
				writeResp(encodeHrefPath(fp, false), false, fb)
			}
		}
		for _, bad := range f.extraHrefs[p] {
			writeResp(bad, true, nil)
		}
	}
	buf.WriteString(`</D:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write(buf.Bytes())
}

func (f *fakeDAVServer) handleMkcol(w http.ResponseWriter, r *http.Request, p string) {
	body, _ := io.ReadAll(r.Body)
	if len(body) > 0 {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if p == "/" || f.shares[p] {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if f.dirs[p] {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if _, isFile := f.files[p]; isFile {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parent := path.Dir(p)
	if !f.dirs[parent] {
		w.WriteHeader(http.StatusConflict)
		return
	}
	f.dirs[p] = true
	w.WriteHeader(http.StatusCreated)
}

func (f *fakeDAVServer) handlePut(w http.ResponseWriter, r *http.Request, p string) {
	if strings.HasSuffix(r.URL.Path, "/") {
		w.WriteHeader(http.StatusConflict)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dirs[p] {
		w.WriteHeader(http.StatusConflict)
		return
	}
	parent := path.Dir(p)
	if !f.dirs[parent] {
		w.WriteHeader(http.StatusConflict)
		return
	}
	_, existed := f.files[p]
	if r.Header.Get("If-None-Match") == "*" && existed {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	f.files[p] = data
	status := f.putStatus
	if existed && status == http.StatusCreated {
		status = http.StatusNoContent
	}
	w.WriteHeader(status)
}

func (f *fakeDAVServer) handleGetHead(w http.ResponseWriter, r *http.Request, p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dirs[p] {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	data, ok := f.files[p]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	etag := sha256ETag(data)
	size := int64(len(data))
	if r.Method == http.MethodHead {
		if badSize, has := f.headBadSize[p]; has {
			size = badSize
		}
		if badETag, has := f.headBadETag[p]; has {
			etag = badETag
		}
	} else if badETag, has := f.getBadETag[p]; has {
		etag = badETag
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		if f.truncateGet[p] && len(data) > 2 {
			_, _ = w.Write(data[:len(data)-2])
			return
		}
		_, _ = w.Write(data)
	}
}

func (f *fakeDAVServer) handleDelete(w http.ResponseWriter, r *http.Request, p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteFail[p] {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if p == "/" || f.shares[p] {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if _, ok := f.files[p]; ok {
		delete(f.files, p)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

type zipEntrySpec struct {
	name string
	data []byte
	mode os.FileMode
}

func writeZipFixture(t *testing.T, zipPath string, entries []zipEntrySpec) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(zipPath), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else if strings.HasSuffix(e.name, "/") {
			hdr.SetMode(os.ModeDir | 0755)
		} else {
			hdr.SetMode(0644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(e.name, "/") && len(e.data) > 0 {
			if _, err := w.Write(e.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, item := range env {
		if v, ok := strings.CutPrefix(item, prefix); ok {
			return v
		}
	}
	return ""
}

// stageScriptOutput mimics backup-prodbox.sh / backup-prodbox-sandbox.sh:
// creates <runID>.zip (WITHOUT manifest.json inside) and then writes
// <runID>.manifest.json sidecar AFTER zip.
func stageScriptOutput(t *testing.T, root, systemID, runID string, payload map[string][]byte, writeSidecar bool) {
	t.Helper()
	runsDir := filepath.Join(root, "runs")
	entries := []zipEntrySpec{{name: runID + "/", mode: os.ModeDir | 0755}, {name: runID + "/data/", mode: os.ModeDir | 0755}}
	for rel, content := range payload {
		entries = append(entries, zipEntrySpec{name: runID + "/" + rel, data: content, mode: 0644})
	}
	entries = append(entries, zipEntrySpec{name: runID + "/backup.log", data: []byte("[2026-05-25 03:30:00] === Backup completed: " + runID + " ===\n"), mode: 0644})
	zipPath := filepath.Join(runsDir, runID+".zip")
	writeZipFixture(t, zipPath, entries)
	if !writeSidecar {
		return
	}
	info, err := os.Stat(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Format(timestampLayout)
	manifestSystem := "prodbox"
	var comps []manifestComponent
	if systemID == prodbox {
		comps = []manifestComponent{
			{"db", "Database", "data/db/brain.db", "4K", true},
			{"brain-data", "Brain Data", "data/brain-data", "8K", true},
			{"brain-sandbox", "Sandbox Apps", "data/brain-sandbox/apps", "Missing", false},
		}
	} else {
		manifestSystem = "prodbox-sandbox"
		comps = []manifestComponent{
			{"apps", "Apps", "data/apps", "4K", true},
			{"upload_images", "Upload Images", "data/upload-images", "4K", true},
			{"skills", "Skills", "data/skills", "4K", true},
			{"brain-data", "Brain Data", "data/brain-data", "4K", true},
		}
	}
	m := manifest{
		System: manifestSystem, RunID: runID, Status: success, StartedAt: now, FinishedAt: now,
		Host: "user@test.local", ZipFile: runID + ".zip", ZipSize: info.Size(),
		Components: comps, BackupLog: "[" + now + "] === Backup completed: " + runID + " ===",
		Stdout: "stdout ok", Stderr: "",
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runsDir, runID+".manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestOkDiskURLValidation(t *testing.T) {
	valid := []struct {
		raw, want, wantParent, wantEndpoint string
		selectable                          bool
	}{
		{"okdisk://nas.local", "okdisk://nas.local", "", "http://nas.local:8773/", false},
		{"  OKDISK://NAS.LOCAL:8773/ ", "okdisk://nas.local", "", "http://nas.local:8773/", false},
		{"okdisk://192.168.1.50:9000/Share/CC Backup/", "okdisk://192.168.1.50:9000/Share/CC%20Backup", "okdisk://192.168.1.50:9000/Share", "http://192.168.1.50:9000/Share/CC%20Backup/", true},
		{"okdisk://[::1]:8773/Share", "okdisk://[::1]/Share", "okdisk://[::1]", "http://[::1]:8773/Share/", true},
		{"okdisk://[::1]:9000/Share/Sub", "okdisk://[::1]:9000/Share/Sub", "okdisk://[::1]:9000/Share", "http://[::1]:9000/Share/Sub/", true},
		{"okdisk://nas.local/Share/Foo%231", "okdisk://nas.local/Share/Foo%231", "okdisk://nas.local/Share", "http://nas.local:8773/Share/Foo%231/", true},
	}
	for _, tc := range valid {
		d, err := parseDiskURL(tc.raw)
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", tc.raw, err)
		}
		ep := d.endpoint(true)
		if d.String() != tc.want || d.parent().String() != tc.wantParent || (d.path != "") != tc.selectable || ep.String() != tc.wantEndpoint {
			t.Fatalf("%q: got url=%q parent=%q selectable=%v ep=%q", tc.raw, d.String(), d.parent().String(), d.path != "", ep.String())
		}
	}
	invalid := []string{
		"", "http://nas.local/Share", "https://nas.local/Share",
		"okdisk://user:pass@nas.local/Share", "okdisk://nas.local/Share?q=1", "okdisk://nas.local/Share#frag",
		"okdisk:///Share", "okdisk://nas.local:/Share", "okdisk://nas.local:0/Share", "okdisk://nas.local:70000/Share",
		"okdisk://999.999.999.999/Share", "okdisk://nas.local/Share/../etc", "okdisk://nas.local/Share/%2e%2e/etc",
		"okdisk://nas.local/Share/a%2fb", "okdisk://nas.local/Share/a%5cb", "okdisk://nas.local/Share/%252e%252e",
		"okdisk://nas.local/Share//sub", "okdisk://nas.local//Share", "okdisk://nas.local/Share/bad\x00name",
		"okdisk://[fe80::1%25en0]/Share", "okdisk://nas.local/Share/\uffff",
	}
	for _, raw := range invalid {
		if d, err := parseDiskURL(raw); err == nil {
			t.Errorf("expected error for %q, got %+v", raw, d)
		}
	}

	for _, goodID := range []string{"2026-05-25-0330", "2026-05-25-0330-59", "2026-05-25-0330-00-01", "2026-05-25-0330-12-deadbeef"} {
		if !validRemoteSnapshotID(goodID) {
			t.Errorf("expected valid remote snapshot id: %q", goodID)
		}
	}
	for _, badID := range []string{"", "2026-tax-return", "20-notes", "2026-99-99-9999", "2026-05-25-0330-60", "2026-05-25-0330-copy", "1999-01-01-0000", "../2026-05-25-0330"} {
		if validRemoteSnapshotID(badID) {
			t.Errorf("expected invalid remote snapshot id: %q", badID)
		}
	}
}

func TestOkDiskBrowseAndMock(t *testing.T) {
	// 1. Mock mode: synthetic tree, no network, no disk writes.
	mc := testConfig(t, nil)
	mc.Mock = true
	mc.Set = func(string, any) error { t.Error("mock persisted settings"); return nil }
	ms := testService(t, mc)

	rootResp := request(t, ms, "POST", "prodbox/browse", `{"url":"okdisk://mock.local:8773/"}`, 200)
	if rootResp["url"] != "okdisk://mock.local" || rootResp["parentURL"] != "" || rootResp["selectable"] != false {
		t.Fatal(rootResp)
	}
	if len(rootResp["folders"].([]any)) != 2 {
		t.Fatal(rootResp["folders"])
	}
	shareResp := request(t, ms, "POST", "prodbox/browse", `{"url":"okdisk://mock.local/Backups"}`, 200)
	if shareResp["parentURL"] != "okdisk://mock.local" || shareResp["selectable"] != true || len(shareResp["folders"].([]any)) != 2 {
		t.Fatal(shareResp)
	}
	leafResp := request(t, ms, "POST", "prodbox/browse", `{"url":"okdisk://mock.local/Backups/CC%20Backup"}`, 200)
	if leafResp["parentURL"] != "okdisk://mock.local/Backups" || leafResp["selectable"] != true || len(leafResp["folders"].([]any)) != 0 {
		t.Fatal(leafResp)
	}
	request(t, ms, "POST", "prodbox/browse", `{"url":"http://bad.local/Share"}`, 400)

	// Switch mock prodbox to okdisk and verify state/run/restore stay synthetic and disk-free.
	request(t, ms, "POST", "prodbox/stop", "", 200)
	upd := request(t, ms, "POST", "prodbox/settings", `{"storageType":"okdisk","okDiskURL":"okdisk://mock.local/Backups/CC%20Backup"}`, 200)
	bState := upd["backup"].(map[string]any)
	if bState["storageType"] != "okdisk" || bState["okDiskURL"] != "okdisk://mock.local/Backups/CC%20Backup" || bState["backupDirectoryPath"] != "okdisk://mock.local/Backups/CC%20Backup/okbraincc-backups-dev/prodbox" {
		t.Fatal(bState)
	}
	if entries, err := os.ReadDir(mc.Home); err != nil || len(entries) != 0 {
		t.Fatal("mock touched disk")
	}

	// 2. Real browse against fake DAV server with poison proxy env vars & untrusted hrefs.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")

	dav := newFakeDAVServer(t, "Backups", "Media")
	dav.mkdir("/Backups/CC Backup")
	dav.mkdir("/Backups/Archive")
	dav.put("/Backups/readme.txt", []byte("not a folder"))
	dav.extraHrefs["/Backups"] = []string{
		"/etc/passwd",
		"/Backups/../Media/",
		"http://evil.example:8773/Backups/phish/",
		"/Backups/CC%20Backup/deep/",
		"/Backups/a%2fb/",
	}

	s := testService(t, testConfig(t, nil))
	shares := request(t, s, "POST", "prodbox/browse", fmt.Sprintf(`{"url":%q}`, dav.okDiskURL("")), 200)
	if shares["selectable"] != false || shares["parentURL"] != "" {
		t.Fatal(shares)
	}
	shareList := shares["folders"].([]any)
	if len(shareList) != 2 || shareList[0].(map[string]any)["name"] != "Backups" || shareList[1].(map[string]any)["name"] != "Media" {
		t.Fatal(shareList)
	}

	sub := request(t, s, "POST", "prodbox/browse", fmt.Sprintf(`{"url":%q}`, dav.okDiskURL("/Backups")), 200)
	if sub["selectable"] != true || sub["parentURL"] != dav.okDiskURL("") {
		t.Fatal(sub)
	}
	subList := sub["folders"].([]any)
	if len(subList) != 2 || subList[0].(map[string]any)["name"] != "Archive" || subList[1].(map[string]any)["name"] != "CC Backup" || subList[1].(map[string]any)["url"] != dav.okDiskURL("/Backups/CC Backup") {
		t.Fatal(subList)
	}

	// Redirect must never be followed.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dav.srv.URL+"/Backups/", http.StatusFound)
	}))
	defer redirectSrv.Close()
	ru, _ := url.Parse(redirectSrv.URL)
	redResp := request(t, s, "POST", "prodbox/browse", fmt.Sprintf(`{"url":"okdisk://%s"}`, ru.Host), 502)
	if !strings.Contains(redResp["error"].(string), "redirect") {
		t.Fatal(redResp)
	}
}

func stateJSON(t *testing.T, s *Service) map[string]any {
	t.Helper()
	b, err := json.Marshal(s.State(url.Values{}))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOkDiskSettingsAndIsolation(t *testing.T) {
	dav := newFakeDAVServer(t, "ShareA", "ShareB")
	c := testConfig(t, nil)
	c.Env = "prod"
	s := testService(t, c)

	// Default is local for both systems.
	st := stateJSON(t, s)["backups"].(map[string]any)
	pb := st[prodbox].(map[string]any)
	sb := st[sandbox].(map[string]any)
	if pb["storageType"] != "local" || pb["okDiskURL"] != "" || sb["storageType"] != "local" || sb["okDiskURL"] != "" {
		t.Fatal(st)
	}
	if _, ok := s.Directory("backup-prodbox"); !ok {
		t.Fatal("expected local prodbox directory")
	}

	// Seed a local snapshot that must survive switching to OkDisk and back.
	localRunID := "2026-05-01-0330"
	stageScriptOutput(t, s.systems[prodbox].root, prodbox, localRunID, map[string][]byte{"data/db/brain.db": []byte("local-db")}, true)
	request(t, s, "POST", "prodbox/refresh", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].loading && len(s.systems[prodbox].dates) == 1 })

	// Invalid storage settings rejected.
	request(t, s, "POST", "prodbox/settings", `{"storageType":"s3"}`, 400)
	request(t, s, "POST", "prodbox/settings", `{"storageType":"okdisk"}`, 400)
	request(t, s, "POST", "prodbox/settings", fmt.Sprintf(`{"storageType":"okdisk","okDiskURL":%q}`, dav.okDiskURL("")), 400)

	// Switch prodbox to OkDisk ShareA; sandbox stays local.
	resp := request(t, s, "POST", "prodbox/settings", fmt.Sprintf(`{"storageType":"okdisk","okDiskURL":%q}`, dav.okDiskURL("/ShareA")), 200)
	pb = resp["backup"].(map[string]any)
	wantPath := dav.okDiskURL("/ShareA/okbraincc-backups/prodbox")
	if pb["storageType"] != "okdisk" || pb["okDiskURL"] != dav.okDiskURL("/ShareA") || pb["backupDirectoryPath"] != wantPath {
		t.Fatal(pb)
	}
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].loading && s.systems[prodbox].status != nil })
	// Old local dates must not leak into OkDisk state!
	s.mu.Lock()
	if len(s.systems[prodbox].dates) != 0 {
		s.mu.Unlock()
		t.Fatalf("stale local dates leaked: %v", s.systems[prodbox].dates)
	}
	s.mu.Unlock()
	if _, ok := s.Directory("backup-prodbox"); ok {
		t.Fatal("Directory should reject okdisk target")
	}
	if _, ok := s.Directory("backup-sandbox"); !ok {
		t.Fatal("sandbox should remain local")
	}

	// Reload service from preferences and verify per-system persistence.
	reloaded := testService(t, c)
	if reloaded.systems[prodbox].dest.kind != okDisk || reloaded.systems[prodbox].dest.folder.String() != dav.okDiskURL("/ShareA") {
		t.Fatalf("prodbox dest not persisted: %+v", reloaded.systems[prodbox].dest)
	}
	if reloaded.systems[sandbox].dest.kind != localDisk {
		t.Fatalf("sandbox dest changed unexpectedly: %+v", reloaded.systems[sandbox].dest)
	}

	// Changing storage while a run is active returns 409.
	started := make(chan struct{})
	release := make(chan struct{})
	s.execute = func(ctx context.Context, v invocation, _ func(string)) (int, error) {
		close(started)
		select {
		case <-release:
			return 1, nil
		case <-ctx.Done():
			return 15, nil
		}
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("backup did not start")
	}
	request(t, s, "POST", "prodbox/settings", `{"storageType":"local"}`, 409)
	close(release)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })

	// Switch back to local: local snapshot is preserved and reappears without stale OkDisk errors.
	request(t, s, "POST", "prodbox/settings", `{"storageType":"local","okDiskURL":""}`, 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].loading && s.systems[prodbox].status != nil })
	backState := stateJSON(t, s)["backups"].(map[string]any)[prodbox].(map[string]any)
	if backState["storageType"] != "local" || backState["okDiskURL"] != "" {
		t.Fatal(backState)
	}
	if errs := backState["status"].(map[string]any)["recentErrors"].([]any); len(errs) != 0 {
		t.Fatalf("stale errors after switching back to local: %v", errs)
	}
	if len(s.systems[prodbox].dates) != 1 || s.systems[prodbox].dates[0] != localRunID {
		t.Fatalf("local snapshot lost: %v", s.systems[prodbox].dates)
	}

	// Corrupt persisted OkDisk preference must NOT silently fall back to local.
	corruptCfg := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              "okdisk://host-only",
		"backupAgent.scheduleEnabled.prodbox":        false,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	corruptSvc := testService(t, corruptCfg)
	request(t, corruptSvc, "POST", "prodbox/refresh", "", 200)
	eventually(t, func() bool {
		corruptSvc.mu.Lock()
		defer corruptSvc.mu.Unlock()
		return !corruptSvc.systems[prodbox].loading && corruptSvc.systems[prodbox].status != nil
	})
	corruptState := stateJSON(t, corruptSvc)["backups"].(map[string]any)[prodbox].(map[string]any)
	if corruptState["storageType"] != okDisk {
		t.Fatalf("corrupt okdisk setting fell back to %v", corruptState["storageType"])
	}
	if errs := corruptState["status"].(map[string]any)["recentErrors"].([]any); len(errs) == 0 {
		t.Fatal("expected configuration error in status.recentErrors")
	}
}

func TestOkDiskRoundTripBothSystems(t *testing.T) {
	dav := newFakeDAVServer(t, "Backups")
	dav.mkdir("/Backups/Team Folder")

	c := testConfig(t, nil)
	c.StateDir = t.TempDir()
	s := testService(t, c)
	selectedURL := dav.okDiskURL("/Backups/Team Folder")

	for _, tc := range []struct {
		sysID, remoteSysDir, optID, wantFlag string
		payload                              map[string][]byte
	}{
		{prodbox, "prodbox", "db", "--db-only", map[string][]byte{"data/db/brain.db": []byte("sqlite-bytes-v1"), "data/brain-data/file.txt": []byte("hello-brain")}},
		{sandbox, "prodbox-sandbox", "upload-images", "--images-only", map[string][]byte{"data/apps/a.txt": []byte("app"), "data/upload-images/img.png": []byte("png-bytes"), "data/skills/s.md": []byte("skill"), "data/brain-data/b.txt": []byte("bd")}},
	} {
		t.Run(tc.sysID, func(t *testing.T) {
			request(t, s, "POST", tc.sysID+"/settings", fmt.Sprintf(`{"storageType":"okdisk","okDiskURL":%q}`, selectedURL), 200)
			eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[tc.sysID].loading })

			var capturedRoot, capturedRunID string
			s.execute = func(ctx context.Context, v invocation, out func(string)) (int, error) {
				capturedRoot = envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
				capturedRunID = envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
				if capturedRoot == s.systems[tc.sysID].root {
					t.Errorf("backup staged into local root instead of temp dir")
				}
				if info, err := os.Stat(capturedRoot); err != nil || info.Mode().Perm() != 0700 {
					t.Errorf("staging root not 0700: %v %v", info, err)
				}
				stageScriptOutput(t, capturedRoot, tc.sysID, capturedRunID, tc.payload, true)
				out("fake backup complete\n")
				return 0, nil
			}

			request(t, s, "POST", tc.sysID+"/run", "", 200)
			eventually(t, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.systems[tc.sysID].active == nil && !s.systems[tc.sysID].loading && s.systems[tc.sysID].status != nil
			})

			// Staging directory must be removed, local root untouched.
			if _, err := os.Stat(capturedRoot); !os.IsNotExist(err) {
				t.Fatalf("staging root leaked: %s", capturedRoot)
			}
			if _, err := os.Stat(s.systems[tc.sysID].root); !os.IsNotExist(err) {
				t.Fatalf("local backup root was created in OkDisk mode: %s", s.systems[tc.sysID].root)
			}
			remoteRuns := "/Backups/Team Folder/okbraincc-backups-dev/" + tc.remoteSysDir + "/runs/"
			if !dav.hasFile(remoteRuns+capturedRunID+".zip") || !dav.hasFile(remoteRuns+capturedRunID+".manifest.json") {
				t.Fatalf("missing uploaded snapshot files in %s", remoteRuns)
			}

			// Fresh machine discovery + restore by download.
			freshCfg := testConfig(t, map[string]any{
				"backupAgent.storageType." + tc.sysID: okDisk,
				"backupAgent.okDiskURL." + tc.sysID:   selectedURL,
			})
			freshCfg.StateDir = t.TempDir()
			fresh := testService(t, freshCfg)

			request(t, fresh, "POST", tc.sysID+"/refresh", "", 200)
			eventually(t, func() bool {
				fresh.mu.Lock()
				defer fresh.mu.Unlock()
				return !fresh.systems[tc.sysID].loading && fresh.systems[tc.sysID].status != nil
			})
			fState := stateJSON(t, fresh)["backups"].(map[string]any)[tc.sysID].(map[string]any)
			fStatus := fState["status"].(map[string]any)
			if fStatus["backupDirectoryExists"] != true || fStatus["requiredComponentsAreCurrent"] != true {
				t.Fatalf("fresh discovery status: %+v", fStatus)
			}
			items := fState["items"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["canRestore"] != true || items[0].(map[string]any)["date"] != capturedRunID {
				t.Fatalf("fresh discovery items: %+v", items)
			}

			// Snapshot detail reads remote sidecar manifest logs & components.
			itemDetail := request(t, fresh, "GET", tc.sysID+"/item?itemId=snapshot-"+capturedRunID, "", 200)
			if !strings.Contains(itemDetail["log"].(string), "Backup completed: "+capturedRunID) {
				t.Fatalf("missing remote manifest log: %+v", itemDetail)
			}

			// Restore verifies download, safe extraction (directory without .zip), and script args.
			var restoreRoot string
			restoredFiles := map[string][]byte{}
			fresh.execute = func(ctx context.Context, v invocation, out func(string)) (int, error) {
				restoreRoot = envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
				if !slices.Equal(v.args, []string{capturedRunID, tc.wantFlag, "--yes"}) {
					t.Errorf("unexpected restore args: %v", v.args)
				}
				if _, err := os.Stat(filepath.Join(restoreRoot, "runs", capturedRunID+".zip")); !os.IsNotExist(err) {
					t.Errorf("raw zip should not be in runs/ when invoking restore script")
				}
				for rel := range tc.payload {
					data, err := os.ReadFile(filepath.Join(restoreRoot, "runs", capturedRunID, rel))
					if err != nil {
						t.Errorf("missing extracted %s: %v", rel, err)
						continue
					}
					restoredFiles[rel] = data
				}
				out("restore ok\n")
				return 0, nil
			}

			request(t, fresh, "POST", tc.sysID+"/restore", fmt.Sprintf(`{"date":%q,"optionId":%q,"confirmed":true}`, capturedRunID, tc.optID), 200)
			eventually(t, func() bool {
				fresh.mu.Lock()
				defer fresh.mu.Unlock()
				return fresh.systems[tc.sysID].active == nil && !fresh.systems[tc.sysID].loading
			})
			for rel, want := range tc.payload {
				if !bytes.Equal(restoredFiles[rel], want) {
					t.Fatalf("restored %s mismatch: got %q want %q", rel, restoredFiles[rel], want)
				}
			}
			if _, err := os.Stat(restoreRoot); !os.IsNotExist(err) {
				t.Fatalf("restore staging dir leaked: %s", restoreRoot)
			}
			// Verify staging parent on fresh machine is completely empty.
			if entries, err := os.ReadDir(filepath.Join(freshCfg.StateDir, "okdisk-staging")); err != nil || len(entries) != 0 {
				t.Fatalf("leftover staging dirs: %v %v", entries, err)
			}
		})
	}
}

func TestOkDiskZipOnlyDiscoveryAndRestore(t *testing.T) {
	dav := newFakeDAVServer(t, "Backups")
	runID := "2026-05-20-0330"
	tmpZip := filepath.Join(t.TempDir(), runID+".zip")
	writeZipFixture(t, tmpZip, []zipEntrySpec{
		{name: runID + "/", mode: os.ModeDir | 0755},
		{name: runID + "/data/", mode: os.ModeDir | 0755},
		{name: runID + "/data/db/brain.db", data: []byte("zip-only-db"), mode: 0644},
	})
	zipBytes, err := os.ReadFile(tmpZip)
	if err != nil {
		t.Fatal(err)
	}
	dav.put("/Backups/okbraincc-backups-dev/prodbox/runs/"+runID+".zip", zipBytes)

	c := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox": okDisk,
		"backupAgent.okDiskURL.prodbox":   dav.okDiskURL("/Backups"),
	})
	s := testService(t, c)
	request(t, s, "POST", "prodbox/refresh", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].loading && s.systems[prodbox].status != nil })

	st := stateJSON(t, s)["backups"].(map[string]any)[prodbox].(map[string]any)
	items := st["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["canRestore"] != true {
		t.Fatalf("zip-only snapshot not restorable: %+v", items)
	}

	var gotDB []byte
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		gotDB, _ = os.ReadFile(filepath.Join(root, "runs", runID, "data", "db", "brain.db"))
		return 0, nil
	}
	request(t, s, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"full","confirmed":true}`, runID), 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if string(gotDB) != "zip-only-db" {
		t.Fatalf("zip-only restore failed: %q", gotDB)
	}
}

func TestOkDiskScheduledBackup(t *testing.T) {
	dav := newFakeDAVServer(t, "Backups")

	// 1. Fresh empty OkDisk share triggers scheduled automatic backup.
	c := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":        okDisk,
		"backupAgent.okDiskURL.prodbox":          dav.okDiskURL("/Backups"),
		"backupAgent.scheduleEnabled.prodbox":    true,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	s := testService(t, c)
	ran := make(chan string, 2)
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		id := envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, id, map[string][]byte{"data/db/brain.db": []byte("auto")}, true)
		ran <- id
		return 0, nil
	}
	s.Start()
	var autoID string
	select {
	case autoID = <-ran:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled OkDisk backup did not run")
	}
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.systems[prodbox].active == nil && !s.systems[prodbox].loading && len(s.systems[prodbox].dates) == 1
	})
	s.Close()
	if !dav.hasFile("/Backups/okbraincc-backups-dev/prodbox/runs/" + autoID + ".zip") {
		t.Fatalf("scheduled backup not uploaded: %s", autoID)
	}

	// 2. Fresh machine sees the recent remote snapshot and does NOT immediately re-run.
	c2 := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              dav.okDiskURL("/Backups"),
		"backupAgent.scheduleEnabled.prodbox":        true,
		"backupAgent.scheduleIntervalMinutes.prodbox": 60,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	s2 := testService(t, c2)
	s2.Start()
	eventually(t, func() bool { s2.mu.Lock(); defer s2.mu.Unlock(); return s2.systems[prodbox].ready })
	s2.Close()

	// 3. Unreachable OkDisk does not spuriously fire SSH backup on Start.
	c3 := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              "okdisk://127.0.0.1:1/Backups",
		"backupAgent.scheduleEnabled.prodbox":        true,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	s3 := testService(t, c3)
	s3.Start()
	eventually(t, func() bool { s3.mu.Lock(); defer s3.mu.Unlock(); return !s3.systems[prodbox].checking })
	s3.mu.Lock()
	if s3.systems[prodbox].ready || s3.systems[prodbox].active != nil {
		s3.mu.Unlock()
		t.Fatal("unreachable OkDisk should not mark ready or start SSH backup")
	}
	s3.mu.Unlock()
	s3.Close()
}

func TestOkDiskCollisionAndScopedRetention(t *testing.T) {
	dav := newFakeDAVServer(t, "Backups")
	runs := "/Backups/okbraincc-backups-dev/prodbox/runs"
	dav.mkdir(runs)
	dav.mkdir(runs + "/user-subdir")
	dav.put("/Backups/important.txt", []byte("keep-share-file"))
	dav.put(runs+"/keep-me.txt", []byte("keep-unrelated-file"))
	// Non-timestamp 20*.zip files and orphan manifests must NEVER be discovered,
	// counted toward retention, or deleted.
	dav.put(runs+"/2026-tax-return.zip", []byte("keep-user-zip"))
	dav.put(runs+"/2026-99-99-9999.zip", []byte("keep-invalid-date-zip"))
	dav.put(runs+"/2099-01-01-0000.manifest.json", []byte(`{"status":"success","components":[]}`))
	dav.put(runs+"/2099-01-02-0000.manifest.json", []byte(`{"status":"success","components":[]}`))
	dav.put("/Backups/okbraincc-backups-dev/prodbox-sandbox/runs/2026-01-01-0000.zip", []byte("keep-sandbox"))

	oldIDs := []string{"2026-01-01-0000", "2026-01-02-0000", "2026-01-03-0000"}
	for _, id := range oldIDs {
		dav.put(runs+"/"+id+".zip", []byte("old-zip-"+id))
		dav.put(runs+"/"+id+".manifest.json", []byte(`{"status":"success","components":[]}`))
	}

	c := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              dav.okDiskURL("/Backups"),
		"backupAgent.retentionCount.prodbox":         2,
		"backupAgent.scheduleEnabled.prodbox":        false,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	s := testService(t, c)

	// 1. Failing backup script must NOT upload or prune old snapshots, and failure stays visible.
	s.execute = func(_ context.Context, v invocation, out func(string)) (int, error) {
		out("simulated script error\n")
		return 2, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	for _, id := range oldIDs {
		if !dav.hasFile(runs + "/" + id + ".zip") {
			t.Fatalf("retention ran after failed script, deleted %s", id)
		}
	}
	st := stateJSON(t, s)["backups"].(map[string]any)[prodbox].(map[string]any)
	if errs := st["status"].(map[string]any)["recentErrors"].([]any); len(errs) == 0 {
		t.Fatal("expected failure in status.recentErrors")
	}
	hasFailedItem := false
	for _, raw := range st["items"].([]any) {
		if raw.(map[string]any)["status"] == failed {
			hasFailedItem = true
		}
	}
	if !hasFailedItem {
		t.Fatalf("failed OkDisk backup disappeared from items: %+v", st["items"])
	}

	// 2. Collision: fake script emits an existing snapshot ID -> refuse overwrite, do NOT delete pre-existing!
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		stageScriptOutput(t, root, prodbox, "2026-01-03-0000", map[string][]byte{"data/db/brain.db": []byte("overwrite-attempt")}, true)
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if got, ok := dav.fileBytes(runs + "/2026-01-03-0000.zip"); !ok || string(got) != "old-zip-2026-01-03-0000" {
		t.Fatalf("collision overwrote or deleted existing snapshot: ok=%v data=%q", ok, got)
	}
	if !dav.hasFile(runs + "/2026-01-01-0000.zip") {
		t.Fatal("retention ran after collision failure")
	}

	// 3. Same-minute collision avoidance via unique OKBRAINCC_BACKUP_RUN_ID + scoped retention after success.
	nowID := time.Now().Format(runLayout)
	dav.put(runs+"/"+nowID+".zip", []byte("existing-same-minute"))
	var generatedID string
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		generatedID = envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, generatedID, map[string][]byte{"data/db/brain.db": []byte("new-db")}, true)
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if generatedID == nowID || !strings.HasPrefix(generatedID, nowID+"-") {
		t.Fatalf("expected collision-free suffix for %s, got %s", nowID, generatedID)
	}
	// Newest 2 snapshots kept (generatedID and nowID); older 3 pruned!
	if !dav.hasFile(runs+"/"+generatedID+".zip") || !dav.hasFile(runs+"/"+nowID+".zip") {
		t.Fatalf("newest snapshots missing: %s, %s", generatedID, nowID)
	}
	for _, id := range oldIDs {
		if dav.hasFile(runs+"/"+id+".zip") || dav.hasFile(runs+"/"+id+".manifest.json") {
			t.Fatalf("old snapshot %s was not pruned", id)
		}
	}
	// Unrelated files, non-timestamp 20*.zip files, orphan manifests, subdirs,
	// and sibling system untouched!
	for _, untouched := range []string{
		"/Backups/important.txt",
		runs + "/keep-me.txt",
		runs + "/2026-tax-return.zip",
		runs + "/2026-99-99-9999.zip",
		runs + "/2099-01-01-0000.manifest.json",
		runs + "/2099-01-02-0000.manifest.json",
		"/Backups/okbraincc-backups-dev/prodbox-sandbox/runs/2026-01-01-0000.zip",
	} {
		if !dav.hasFile(untouched) {
			t.Fatalf("scoped retention deleted unrelated file: %s", untouched)
		}
	}
	if !dav.hasDir(runs + "/user-subdir") {
		t.Fatal("scoped retention deleted unrelated subdir")
	}
	// Discovery must also ignore non-timestamp 20*.zip and orphan manifests.
	s.mu.Lock()
	gotDates := slices.Clone(s.systems[prodbox].dates)
	s.mu.Unlock()
	if !slices.Equal(gotDates, []string{generatedID, nowID}) {
		t.Fatalf("discovery included non-snapshot or orphan files: got %v, want [%s %s]", gotDates, generatedID, nowID)
	}
}

func TestOkDiskErrorsAndCancellation(t *testing.T) {
	dav := newFakeDAVServer(t, "Backups")
	c := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              dav.okDiskURL("/Backups"),
		"backupAgent.scheduleEnabled.prodbox":        false,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	c.StateDir = t.TempDir()
	s := testService(t, c)
	runs := "/Backups/okbraincc-backups-dev/prodbox/runs"

	// 1. Script succeeds with exit 0 but produces no zip -> refused, nothing uploaded.
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		_ = os.MkdirAll(filepath.Join(envValue(v.env, "OKBRAINCC_BACKUP_ROOT"), "runs"), 0700)
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if s.systems[prodbox].runs[0].Status != failed {
		t.Fatal("expected failure when script produced no zip")
	}

	// 2. HEAD verification detects wrong Content-Length after PUT -> fails without unconditional DELETE or retention.
	countDeletes := func() int {
		dav.mu.Lock()
		defer dav.mu.Unlock()
		n := 0
		for _, req := range dav.requests {
			if strings.HasPrefix(req, "DELETE ") {
				n++
			}
		}
		return n
	}
	deletesBefore := countDeletes()
	var badID string
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		badID = envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, badID, map[string][]byte{"data/db/brain.db": []byte("payload")}, true)
		dav.mu.Lock()
		dav.headBadSize[runs+"/"+badID+".zip"] = 999999
		dav.mu.Unlock()
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if s.systems[prodbox].runs[0].Status != failed {
		t.Fatal("expected HEAD size mismatch failure")
	}
	if countDeletes() != deletesBefore {
		t.Fatal("failed HEAD verification must not issue unconditional DELETE")
	}
	dav.mu.Lock()
	delete(dav.headBadSize, runs+"/"+badID+".zip")
	dav.mu.Unlock()

	// 2b. Script leaving unarchived run dir (unzip -t failure branch) is refused before upload.
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		id := envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, id, map[string][]byte{"data/db/brain.db": []byte("payload")}, true)
		_ = os.MkdirAll(filepath.Join(root, "runs", id), 0700)
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if s.systems[prodbox].runs[0].Status != failed {
		t.Fatal("expected failure when script kept unarchived run directory")
	}

	// 2c. Optional sidecar manifest failure keeps verified ZIP intact & restorable, skips retention, no DELETE.
	dav.mu.Lock()
	dav.beforeHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, ".manifest.json") {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	}
	dav.mu.Unlock()
	deletesBefore = countDeletes()
	var manifestFailID string
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		manifestFailID = envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, manifestFailID, map[string][]byte{"data/db/brain.db": []byte("kept-without-manifest")}, true)
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	dav.mu.Lock()
	dav.beforeHook = nil
	dav.mu.Unlock()
	if !dav.hasFile(runs + "/" + manifestFailID + ".zip") {
		t.Fatalf("verified ZIP %s was deleted after optional manifest failure", manifestFailID)
	}
	if dav.hasFile(runs + "/" + manifestFailID + ".manifest.json") {
		t.Fatal("failed manifest unexpectedly present")
	}
	if countDeletes() != deletesBefore {
		t.Fatal("manifest upload failure must not issue DELETE or prune retention")
	}
	mfState := stateJSON(t, s)["backups"].(map[string]any)[prodbox].(map[string]any)
	if errs := mfState["status"].(map[string]any)["recentErrors"].([]any); len(errs) == 0 {
		t.Fatal("expected manifest upload warning in status.recentErrors")
	}
	var restoredNoManifest []byte
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		restoredNoManifest, _ = os.ReadFile(filepath.Join(root, "runs", manifestFailID, "data", "db", "brain.db"))
		return 0, nil
	}
	request(t, s, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"db","confirmed":true}`, manifestFailID), 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if string(restoredNoManifest) != "kept-without-manifest" {
		t.Fatalf("verified ZIP without manifest failed restore: %q", restoredNoManifest)
	}

	// 3. Download ETag mismatch & truncation reject restore before invoking script.
	snapID := "2026-05-22-0330"
	tmpZip := filepath.Join(t.TempDir(), snapID+".zip")
	writeZipFixture(t, tmpZip, []zipEntrySpec{
		{name: snapID + "/", mode: os.ModeDir | 0755},
		{name: snapID + "/data/db/brain.db", data: []byte("real-bytes"), mode: 0644},
	})
	zBytes, _ := os.ReadFile(tmpZip)
	dav.put(runs+"/"+snapID+".zip", zBytes)

	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		t.Errorf("restore script should not run on corrupt download: %v", v)
		return 0, nil
	}
	dav.mu.Lock()
	dav.getBadETag[runs+"/"+snapID+".zip"] = `"` + strings.Repeat("0", 64) + `"`
	dav.mu.Unlock()
	request(t, s, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"full","confirmed":true}`, snapID), 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if s.systems[prodbox].runs[0].Status != failed {
		t.Fatal("expected checksum mismatch restore failure")
	}
	dav.mu.Lock()
	delete(dav.getBadETag, runs+"/"+snapID+".zip")
	dav.truncateGet[runs+"/"+snapID+".zip"] = true
	dav.mu.Unlock()
	request(t, s, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"full","confirmed":true}`, snapID), 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if s.systems[prodbox].runs[0].Status != failed {
		t.Fatal("expected truncated download restore failure")
	}
	dav.mu.Lock()
	delete(dav.truncateGet, runs+"/"+snapID+".zip")
	dav.mu.Unlock()

	// 4. Cancellation mid-PUT stops cleanly without issuing unconditional DELETE, and cleans up staging.
	deletesBefore = countDeletes()
	putEntered := make(chan struct{}, 1)
	putRelease := make(chan struct{})
	defer close(putRelease)
	dav.mu.Lock()
	dav.beforeHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, ".zip") {
			select {
			case putEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-putRelease:
			}
			return true
		}
		return false
	}
	dav.mu.Unlock()
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		id := envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, id, map[string][]byte{"data/db/brain.db": []byte("cancel-me")}, true)
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	select {
	case <-putEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("PUT never started")
	}
	request(t, s, "POST", "prodbox/stop", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if s.systems[prodbox].runs[0].Status != stopped {
		t.Fatalf("expected stopped status after cancel, got %s", s.systems[prodbox].runs[0].Status)
	}
	if countDeletes() != deletesBefore {
		t.Fatal("canceled PUT must not issue unconditional DELETE")
	}
	if entries, err := os.ReadDir(filepath.Join(c.StateDir, "okdisk-staging")); err != nil || len(entries) != 0 {
		t.Fatalf("staging not cleaned after cancel: %v %v", entries, err)
	}

	// 5. PUT 204 No Content is accepted just like 201 Created.
	dav.mu.Lock()
	dav.beforeHook = nil
	dav.putStatus = http.StatusNoContent
	dav.mu.Unlock()
	var ok204ID string
	s.execute = func(_ context.Context, v invocation, _ func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		ok204ID = envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, ok204ID, map[string][]byte{"data/db/brain.db": []byte("put-204-ok")}, true)
		return 0, nil
	}
	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if !dav.hasFile(runs + "/" + ok204ID + ".zip") {
		t.Fatalf("PUT 204 upload did not succeed: %s", ok204ID)
	}

	// 6. Cancellation mid-GET download during restore stops cleanly and cleans up staging.
	getEntered := make(chan struct{}, 1)
	getRelease := make(chan struct{})
	defer close(getRelease)
	dav.mu.Lock()
	dav.beforeHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, ".zip") {
			select {
			case getEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-getRelease:
			}
			return true
		}
		return false
	}
	dav.mu.Unlock()
	request(t, s, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"full","confirmed":true}`, ok204ID), 200)
	select {
	case <-getEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("GET download never started")
	}
	request(t, s, "POST", "prodbox/stop", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].active == nil && !s.systems[prodbox].loading })
	if s.systems[prodbox].runs[0].Status != stopped {
		t.Fatalf("expected stopped status after restore cancel, got %s", s.systems[prodbox].runs[0].Status)
	}
	if entries, err := os.ReadDir(filepath.Join(c.StateDir, "okdisk-staging")); err != nil || len(entries) != 0 {
		t.Fatalf("staging not cleaned after restore cancel: %v %v", entries, err)
	}
}

func TestOkDiskAnchorNotStuckAfterRefreshRevisionBump(t *testing.T) {
	dav := newFakeDAVServer(t, "Backups")
	anchorEntered := make(chan struct{}, 1)
	anchorRelease := make(chan struct{})
	var mu sync.Mutex
	failRefresh := true
	firstPropfind := true

	dav.beforeHook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PROPFIND" {
			return false
		}
		mu.Lock()
		if firstPropfind {
			firstPropfind = false
			mu.Unlock()
			anchorEntered <- struct{}{}
			<-anchorRelease
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		shouldFail := failRefresh
		mu.Unlock()
		if shouldFail {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	}

	c := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              dav.okDiskURL("/Backups"),
		"backupAgent.scheduleEnabled.prodbox":        false,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	s := testService(t, c)
	s.Start()

	select {
	case <-anchorEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("initial loadAnchor did not start")
	}

	// Refresh bumps revision while initial loadAnchor is still in flight, and fails.
	request(t, s, "POST", "prodbox/refresh", "", 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].loading })

	// Now let the stale loadAnchor finish; b.checking must clear so retries work.
	close(anchorRelease)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].checking })

	// Once OkDisk recovers, Wake must trigger a fresh loadAnchor and mark ready.
	mu.Lock()
	failRefresh = false
	mu.Unlock()
	s.Wake()
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.systems[prodbox].ready && !s.systems[prodbox].checking })
}

func TestArchiveSafetyRejectsUntrustedPaths(t *testing.T) {
	runID := "2026-05-25-0330"
	badCases := []struct {
		name    string
		entries []zipEntrySpec
	}{
		{"traversal", []zipEntrySpec{{name: runID + "/data/ok.txt", data: []byte("ok")}, {name: runID + "/../../escape.txt", data: []byte("bad")}}},
		{"top_traversal", []zipEntrySpec{{name: "../escape.txt", data: []byte("bad")}}},
		{"absolute", []zipEntrySpec{{name: "/tmp/escape.txt", data: []byte("bad")}}},
		{"backslash", []zipEntrySpec{{name: runID + `\data\escape.txt`, data: []byte("bad")}}},
		{"wrong_root", []zipEntrySpec{{name: "2026-05-24-0000/data/db/brain.db", data: []byte("bad")}}},
		{"symlink", []zipEntrySpec{{name: runID + "/data/ok.txt", data: []byte("ok")}, {name: runID + "/data/link", data: []byte("/etc/passwd"), mode: os.ModeSymlink | 0777}}},
		{"fifo", []zipEntrySpec{{name: runID + "/data/pipe", mode: os.ModeNamedPipe | 0600}}},
		{"duplicate", []zipEntrySpec{{name: runID + "/data/a.txt", data: []byte("1")}, {name: runID + "/data/a.txt", data: []byte("2")}}},
		{"missing_data", []zipEntrySpec{{name: runID + "/backup.log", data: []byte("log")}}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			zp := filepath.Join(t.TempDir(), runID+".zip")
			writeZipFixture(t, zp, tc.entries)
			dest := filepath.Join(t.TempDir(), "runs")
			if _, err := extractBackupZip(context.Background(), zp, dest, runID); err == nil {
				t.Fatalf("expected %s archive to be rejected", tc.name)
			}
			if _, err := os.Stat(filepath.Join(dest, runID)); !os.IsNotExist(err) {
				t.Fatalf("failed extraction left directory behind for %s", tc.name)
			}
		})
	}

	// Valid archive without manifest.json inside extracts cleanly and strips setuid while keeping +x.
	goodZip := filepath.Join(t.TempDir(), runID+".zip")
	writeZipFixture(t, goodZip, []zipEntrySpec{
		{name: runID + "/", mode: os.ModeDir | 0755},
		{name: runID + "/data/", mode: os.ModeDir | 0755},
		{name: runID + "/data/apps/run.sh", data: []byte("#!/bin/sh\n"), mode: os.ModeSetuid | 0755},
	})
	dest := filepath.Join(t.TempDir(), "runs")
	runDir, err := extractBackupZip(context.Background(), goodZip, dest, runID)
	if err != nil {
		t.Fatalf("valid archive failed: %v", err)
	}
	info, err := os.Stat(filepath.Join(runDir, "data", "apps", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSetuid != 0 || info.Mode().Perm()&0100 == 0 {
		t.Fatalf("unexpected extracted permissions: %v", info.Mode())
	}
}

func TestOkDiskRealZipAndFakeBashAgent(t *testing.T) {
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip binary not available")
	}
	dav := newFakeDAVServer(t, "Backups")
	c := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              dav.okDiskURL("/Backups"),
		"backupAgent.scheduleEnabled.prodbox":        false,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	c.StateDir = t.TempDir()
	outMarker := filepath.Join(t.TempDir(), "restored.txt")

	// Install inert fake bash backup & restore scripts (no SSH) mirroring the
	// actual zip-then-manifest backup format and directory-preferred restore format.
	agentDir := filepath.Join(c.Resources, "BackupAgent")
	fakeBackup := `#!/usr/bin/env bash
set -euo pipefail
RUN_ID="${OKBRAINCC_BACKUP_RUN_ID:-2026-05-25-0330}"
RUNS_DIR="$OKBRAINCC_BACKUP_ROOT/runs"
RUN_DIR="$RUNS_DIR/$RUN_ID"
mkdir -p "$RUN_DIR/data/db" "$RUN_DIR/data/brain-data"
printf 'sqlite-real-zip-content' > "$RUN_DIR/data/db/brain.db"
printf 'brain-data-content' > "$RUN_DIR/data/brain-data/hello.txt"
printf '[2026-05-25 03:30:00] === Backup completed: %s ===\n' "$RUN_ID" > "$RUN_DIR/backup.log"
(cd "$RUNS_DIR" && zip -qr "$RUN_ID.zip" "$RUN_ID/")
cat > "$RUNS_DIR/$RUN_ID.manifest.json" <<JSON
{"system":"prodbox","run_id":"$RUN_ID","status":"success","started_at":"2026-05-25 03:30:00","finished_at":"2026-05-25 03:30:10","remote_host":"$OKBRAINCC_BACKUP_REMOTE_HOST","zip_file":"$RUN_ID.zip","zip_size_bytes":100,"components":[{"id":"db","title":"Database","relative_path":"data/db/brain.db","size":"4K","exists":true},{"id":"brain-data","title":"Brain Data","relative_path":"data/brain-data","size":"4K","exists":true}],"backup_log_tail":"ok","stdout_log_tail":"","stderr_log_tail":""}
JSON
rm -rf "$RUN_DIR"
`
	fakeRestore := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
RUN_ID="$1"
RUNS_DIR="$OKBRAINCC_BACKUP_ROOT/runs"
if [ -f "$RUNS_DIR/$RUN_ID.zip" ]; then
  echo "ERROR: raw zip should not be present for OkDisk restore" >&2
  exit 9
fi
if [ ! -d "$RUNS_DIR/$RUN_ID/data" ]; then
  echo "ERROR: extracted directory missing" >&2
  exit 8
fi
cat "$RUNS_DIR/$RUN_ID/data/db/brain.db" > %q
echo "=== Restore completed ==="
`, outMarker)
	fixture(t, filepath.Join(agentDir, "backup-prodbox.sh"), fakeBackup)
	fixture(t, filepath.Join(agentDir, "restore-prodbox.sh"), fakeRestore)

	s := New(c) // Uses real runScript!
	t.Cleanup(s.Close)

	request(t, s, "POST", "prodbox/run", "", 200)
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.systems[prodbox].active == nil && !s.systems[prodbox].loading && len(s.systems[prodbox].dates) == 1
	})
	s.mu.Lock()
	runID := s.systems[prodbox].dates[0]
	s.mu.Unlock()

	request(t, s, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"db","confirmed":true}`, runID), 200)
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.systems[prodbox].active == nil && !s.systems[prodbox].loading
	})
	got, err := os.ReadFile(outMarker)
	if err != nil || string(got) != "sqlite-real-zip-content" {
		t.Fatalf("real zip + bash restore failed: %q %v (run=%+v)", got, err, s.systems[prodbox].runs[0])
	}

	// Verify untrusted zip on OkDisk fails extraction and NEVER invokes fakeRestore.
	_ = os.Remove(outMarker)
	badID := "2026-05-26-0000"
	badZip := filepath.Join(t.TempDir(), badID+".zip")
	writeZipFixture(t, badZip, []zipEntrySpec{
		{name: badID + "/data/db/brain.db", data: []byte("ok")},
		{name: badID + "/../../pwned.txt", data: []byte("escape")},
	})
	badBytes, _ := os.ReadFile(badZip)
	dav.put("/Backups/okbraincc-backups-dev/prodbox/runs/"+badID+".zip", badBytes)
	request(t, s, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"db","confirmed":true}`, badID), 200)
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.systems[prodbox].active == nil && !s.systems[prodbox].loading
	})
	if s.systems[prodbox].runs[0].Status != failed {
		t.Fatal("expected malicious OkDisk zip restore to fail")
	}
	if _, err := os.Stat(outMarker); !os.IsNotExist(err) {
		t.Fatal("restore script was invoked on malicious zip!")
	}
}

// TestOkDiskLiveFixtureIntegration exercises the full browse/backup/discover/restore/retention
// pipeline against a real disposable OKDisk WebDAV server when OKBRAINCC_TEST_OKDISK_URL
// is set (e.g. via okdisk/dav-fixture.sh run -- go test ...).
func TestOkDiskLiveFixtureIntegration(t *testing.T) {
	rawURL := strings.TrimSpace(os.Getenv("OKBRAINCC_TEST_OKDISK_URL"))
	if rawURL == "" {
		t.Skip("set OKBRAINCC_TEST_OKDISK_URL to run live OKDisk fixture integration")
	}
	selected, err := parseDiskURL(rawURL)
	if err != nil || !selected.isValidFolder() {
		t.Fatalf("invalid OKBRAINCC_TEST_OKDISK_URL %q: %v", rawURL, err)
	}

	c := testConfig(t, nil)
	c.StateDir = t.TempDir()
	s := testService(t, c)

	// 1. Browse root (host-only) -> shares, then browse selected folder.
	rootURL := (&url.URL{Scheme: okDisk, Host: selected.host}).String()
	rootBrowse := request(t, s, "POST", "prodbox/browse", fmt.Sprintf(`{"url":%q}`, rootURL), 200)
	if rootBrowse["selectable"] != false || rootBrowse["parentURL"] != "" || len(rootBrowse["folders"].([]any)) == 0 {
		t.Fatalf("live root browse unexpected: %+v", rootBrowse)
	}
	subBrowse := request(t, s, "POST", "prodbox/browse", fmt.Sprintf(`{"url":%q}`, selected.String()), 200)
	if subBrowse["selectable"] != true {
		t.Fatalf("live folder browse unexpected: %+v", subBrowse)
	}

	// 2. Configure prodbox -> OkDisk with retention=1, run two backups to verify collision avoidance + retention.
	request(t, s, "POST", "prodbox/settings", fmt.Sprintf(`{"storageType":"okdisk","okDiskURL":%q,"retentionCount":1,"isEnabled":false}`, selected.String()), 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[prodbox].loading })

	var ids []string
	s.execute = func(_ context.Context, v invocation, out func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		id := envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, prodbox, id, map[string][]byte{
			"data/db/brain.db":        []byte("live-db-" + id),
			"data/brain-data/note.md": []byte("live-note-" + id),
		}, true)
		ids = append(ids, id)
		out("staged " + id + "\n")
		return 0, nil
	}

	for range 2 {
		request(t, s, "POST", "prodbox/run", "", 200)
		eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.systems[prodbox].active == nil && !s.systems[prodbox].loading
		})
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("expected two distinct snapshot ids, got %v", ids)
	}

	// 3. Fresh machine discovers ONLY the retained newest snapshot (retention=1 pruned ids[0]) and restores it.
	freshCfg := testConfig(t, map[string]any{
		"backupAgent.storageType.prodbox":            okDisk,
		"backupAgent.okDiskURL.prodbox":              selected.String(),
		"backupAgent.scheduleEnabled.prodbox":        false,
		"backupAgent.scheduleEnabled.prodboxSandbox": false,
	})
	freshCfg.StateDir = t.TempDir()
	fresh := testService(t, freshCfg)
	request(t, fresh, "POST", "prodbox/refresh", "", 200)
	eventually(t, func() bool {
		fresh.mu.Lock()
		defer fresh.mu.Unlock()
		return !fresh.systems[prodbox].loading && fresh.systems[prodbox].status != nil
	})
	fresh.mu.Lock()
	discovered := slices.Clone(fresh.systems[prodbox].dates)
	fresh.mu.Unlock()
	if !slices.Equal(discovered, []string{ids[1]}) {
		t.Fatalf("expected retained snapshot [%s], discovered %v", ids[1], discovered)
	}

	var restoredDB []byte
	fresh.execute = func(_ context.Context, v invocation, out func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		restoredDB, _ = os.ReadFile(filepath.Join(root, "runs", ids[1], "data", "db", "brain.db"))
		out("restored live fixture\n")
		return 0, nil
	}
	request(t, fresh, "POST", "prodbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"db","confirmed":true}`, ids[1]), 200)
	eventually(t, func() bool {
		fresh.mu.Lock()
		defer fresh.mu.Unlock()
		return fresh.systems[prodbox].active == nil && !fresh.systems[prodbox].loading
	})
	if string(restoredDB) != "live-db-"+ids[1] {
		t.Fatalf("live fixture restore content mismatch: %q", restoredDB)
	}

	// 4. Sandbox system also works independently against the same selected folder.
	request(t, s, "POST", "prodboxSandbox/settings", fmt.Sprintf(`{"storageType":"okdisk","okDiskURL":%q,"retentionCount":2,"isEnabled":false}`, selected.String()), 200)
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.systems[sandbox].loading })
	var sbID string
	s.execute = func(_ context.Context, v invocation, out func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		sbID = envValue(v.env, "OKBRAINCC_BACKUP_RUN_ID")
		stageScriptOutput(t, root, sandbox, sbID, map[string][]byte{
			"data/apps/a.txt":        []byte("live-sb-" + sbID),
			"data/upload-images/i":   []byte("img"),
			"data/skills/s.md":       []byte("skill"),
			"data/brain-data/bd.txt": []byte("bd"),
		}, true)
		out("staged sandbox " + sbID + "\n")
		return 0, nil
	}
	request(t, s, "POST", "prodboxSandbox/run", "", 200)
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.systems[sandbox].active == nil && !s.systems[sandbox].loading
	})
	var restoredSB []byte
	fresh.systems[sandbox].dest = destination{kind: okDisk, folder: selected}
	fresh.execute = func(_ context.Context, v invocation, out func(string)) (int, error) {
		root := envValue(v.env, "OKBRAINCC_BACKUP_ROOT")
		restoredSB, _ = os.ReadFile(filepath.Join(root, "runs", sbID, "data", "apps", "a.txt"))
		out("restored live sandbox\n")
		return 0, nil
	}
	request(t, fresh, "POST", "prodboxSandbox/restore", fmt.Sprintf(`{"date":%q,"optionId":"apps","confirmed":true}`, sbID), 200)
	eventually(t, func() bool {
		fresh.mu.Lock()
		defer fresh.mu.Unlock()
		return fresh.systems[sandbox].active == nil && !fresh.systems[sandbox].loading
	})
	if string(restoredSB) != "live-sb-"+sbID {
		t.Fatalf("live sandbox restore mismatch: %q", restoredSB)
	}
}

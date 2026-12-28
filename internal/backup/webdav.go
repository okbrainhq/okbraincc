package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	propfindBody     = `<?xml version="1.0" encoding="utf-8"?><D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getetag/></D:prop></D:propfind>`
	maxPropfindBytes = 4 << 20
	maxManifestBytes = 2 << 20
	maxArchiveBytes  = 128 << 30
)

var (
	errDAVNotFound     = errors.New("not found")
	errDAVExists       = errors.New("already exists")
	strongSHA256ETagRe = regexp.MustCompile(`^"([0-9a-f]{64})"$`)
)

type davEntry struct {
	name      string
	directory bool
	size      int64
	etag      string
}

type davStat struct {
	exists bool
	size   int64
	etag   string
}

type davClient struct {
	transport *http.Transport
	http      *http.Client
}

func newDAVClient() *davClient {
	tr := &http.Transport{
		Proxy:                 nil, // Never route trusted LAN WebDAV through system or env proxies.
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   4,
		DisableCompression:    true, // Preserve exact raw bytes and Content-Length on GET/HEAD.
	}
	return &davClient{
		transport: tr,
		http: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *davClient) close() {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

func parseSHA256ETag(etag string) (string, bool) {
	m := strongSHA256ETagRe.FindStringSubmatch(strings.TrimSpace(etag))
	if len(m) != 2 {
		return "", false
	}
	return m[1], true
}

func checkNoRedirect(resp *http.Response) error {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("unexpected redirect (HTTP %d)", resp.StatusCode)
	}
	return nil
}

type davMultistatus struct {
	XMLName   xml.Name      `xml:"multistatus"`
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href      string        `xml:"href"`
	Propstats []davPropstat `xml:"propstat"`
}

type davPropstat struct {
	Prop   davProp `xml:"prop"`
	Status string  `xml:"status"`
}

type davProp struct {
	ResourceType  davResourceType `xml:"resourcetype"`
	ContentLength string          `xml:"getcontentlength"`
	ETag          string          `xml:"getetag"`
}

type davElement struct {
	XMLName xml.Name
}

type davResourceType struct {
	Children []davElement `xml:",any"`
}

func isOKPropstat(status string) bool {
	fields := strings.Fields(status)
	return len(fields) >= 2 && fields[1] == "200"
}

func isDAVNamespace(space string) bool {
	return space == "" || space == "DAV:"
}

func sameDAVEndpointHost(a, b string) bool {
	norm := func(host string) string {
		u := url.URL{Scheme: "http", Host: host}
		h := strings.ToLower(u.Hostname())
		if ip, err := netip.ParseAddr(h); err == nil {
			if ip.Is6() {
				h = "[" + ip.String() + "]"
			} else {
				h = ip.String()
			}
		}
		port := u.Port()
		if port == "" {
			port = "80"
		}
		return h + ":" + port
	}
	return norm(a) == norm(b)
}

func parseDAVHref(raw string, base diskURL) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || !safeDAVPath(u) {
		return "", false
	}
	if u.Scheme != "" || u.Host != "" {
		if !strings.EqualFold(u.Scheme, "http") || u.Host == "" {
			return "", false
		}
		if !sameDAVEndpointHost(u.Host, base.endpoint(false).Host) {
			return "", false
		}
	}
	return strings.TrimSuffix(u.Path, "/"), true
}

func (c *davClient) propfind(ctx context.Context, d diskURL, depth string) ([]davResponse, error) {
	u := d.endpoint(true)
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", u.String(), strings.NewReader(propfindBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Depth", depth)
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkNoRedirect(resp); err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, errDAVNotFound
	}
	if resp.StatusCode != http.StatusMultiStatus {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPropfindBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPropfindBytes {
		return nil, errors.New("PROPFIND response exceeded size limit")
	}
	var ms davMultistatus
	if err := xml.Unmarshal(data, &ms); err != nil {
		return nil, fmt.Errorf("invalid WebDAV XML: %w", err)
	}
	if !strings.EqualFold(ms.XMLName.Local, "multistatus") || !isDAVNamespace(ms.XMLName.Space) {
		return nil, errors.New("unexpected WebDAV XML root")
	}
	return ms.Responses, nil
}

func extractEntryProps(r davResponse) (directory bool, size int64, etag string, ok bool) {
	size = -1
	for _, ps := range r.Propstats {
		if !isOKPropstat(ps.Status) {
			continue
		}
		ok = true
		for _, ch := range ps.Prop.ResourceType.Children {
			if strings.EqualFold(ch.XMLName.Local, "collection") && isDAVNamespace(ch.XMLName.Space) {
				directory = true
			}
		}
		if s := strings.TrimSpace(ps.Prop.ContentLength); s != "" {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
				size = n
			}
		}
		if e := strings.TrimSpace(ps.Prop.ETag); e != "" {
			etag = e
		}
	}
	return directory, size, etag, ok
}

func (c *davClient) list(ctx context.Context, d diskURL) ([]davEntry, error) {
	responses, err := c.propfind(ctx, d, "1")
	if err != nil {
		return nil, err
	}
	prefix := d.path + "/"
	seen := make(map[string]bool)
	entries := []davEntry{}
	for _, r := range responses {
		p, valid := parseDAVHref(r.Href, d)
		if !valid || p == d.path {
			continue
		}
		if !strings.HasPrefix(p, prefix) {
			continue
		}
		name := p[len(prefix):]
		if strings.Contains(name, "/") || !safeSegment(name) || seen[name] {
			continue
		}
		dir, size, etag, ok := extractEntryProps(r)
		if !ok {
			continue
		}
		seen[name] = true
		entries = append(entries, davEntry{name: name, directory: dir, size: size, etag: etag})
	}
	sort.Slice(entries, func(i, j int) bool {
		li, lj := strings.ToLower(entries[i].name), strings.ToLower(entries[j].name)
		if li != lj {
			return li < lj
		}
		return entries[i].name < entries[j].name
	})
	return entries, nil
}

func (c *davClient) statDir(ctx context.Context, d diskURL) (exists, isDir bool, err error) {
	responses, err := c.propfind(ctx, d, "0")
	if errors.Is(err, errDAVNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	for _, r := range responses {
		p, valid := parseDAVHref(r.Href, d)
		if !valid || p != d.path {
			continue
		}
		dir, _, _, ok := extractEntryProps(r)
		if ok {
			return true, dir, nil
		}
	}
	return false, false, errors.New("missing target entry in PROPFIND response")
}

func (c *davClient) ensureDir(ctx context.Context, base diskURL, segments ...string) error {
	exists, isDir, err := c.statDir(ctx, base)
	if err != nil {
		return fmt.Errorf("checking OkDisk folder %s: %w", base.String(), err)
	}
	if !exists {
		return fmt.Errorf("selected OkDisk folder does not exist: %s", base.String())
	}
	if !isDir {
		return fmt.Errorf("selected OkDisk path is not a folder: %s", base.String())
	}
	cur := base
	for _, seg := range segments {
		if !safeSegment(seg) {
			return fmt.Errorf("invalid OkDisk folder segment: %q", seg)
		}
		cur = cur.child(seg)
		u := cur.endpoint(false)
		req, err := http.NewRequestWithContext(ctx, "MKCOL", u.String(), nil)
		if err != nil {
			return err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("creating OkDisk folder %s: %w", cur.String(), err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if err := checkNoRedirect(resp); err != nil {
			return fmt.Errorf("creating OkDisk folder %s: %w", cur.String(), err)
		}
		switch resp.StatusCode {
		case http.StatusCreated:
			continue
		case http.StatusMethodNotAllowed:
			// RFC 4918 returns 405 when a resource already exists at the target;
			// verify it is actually a collection and not a file or read-only error.
			ex, dir, statErr := c.statDir(ctx, cur)
			if statErr != nil {
				return fmt.Errorf("verifying OkDisk folder %s: %w", cur.String(), statErr)
			}
			if !ex || !dir {
				return fmt.Errorf("OkDisk path %s is not a writable folder (HTTP 405)", cur.String())
			}
		default:
			return fmt.Errorf("creating OkDisk folder %s failed (HTTP %d)", cur.String(), resp.StatusCode)
		}
	}
	return nil
}

func (c *davClient) head(ctx context.Context, fileURL diskURL) (davStat, error) {
	u := fileURL.endpoint(false)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if err != nil {
		return davStat{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return davStat{}, err
	}
	resp.Body.Close()
	if err := checkNoRedirect(resp); err != nil {
		return davStat{}, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return davStat{exists: false, size: -1}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return davStat{}, fmt.Errorf("HEAD %s failed (HTTP %d)", fileURL.String(), resp.StatusCode)
	}
	return davStat{
		exists: true,
		size:   resp.ContentLength,
		etag:   strings.TrimSpace(resp.Header.Get("ETag")),
	}, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *davClient) putFile(ctx context.Context, fileURL diskURL, localPath, contentType string, noOverwrite bool) (int64, string, error) {
	info, err := os.Lstat(localPath)
	if err != nil {
		return 0, "", err
	}
	if !info.Mode().IsRegular() {
		return 0, "", fmt.Errorf("staged upload path is not a regular file: %s", localPath)
	}
	size := info.Size()
	if noOverwrite {
		st, err := c.head(ctx, fileURL)
		if err != nil {
			return 0, "", fmt.Errorf("checking target before upload: %w", err)
		}
		if st.exists {
			return 0, "", fmt.Errorf("%w: %s", errDAVExists, fileURL.String())
		}
	}
	f, err := os.Open(localPath)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()

	hasher := sha256.New()
	counter := &countingReader{r: io.TeeReader(f, hasher)}
	u := fileURL.endpoint(false)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), counter)
	if err != nil {
		return 0, "", err
	}
	req.ContentLength = size
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if noOverwrite {
		req.Header.Set("If-None-Match", "*")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if err := checkNoRedirect(resp); err != nil {
		return 0, "", err
	}
	if resp.StatusCode == http.StatusPreconditionFailed {
		return 0, "", fmt.Errorf("%w: %s", errDAVExists, fileURL.String())
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return 0, "", fmt.Errorf("PUT %s failed (HTTP %d)", fileURL.String(), resp.StatusCode)
	}
	if counter.n != size {
		return 0, "", fmt.Errorf("short read while uploading %s: sent %d of %d bytes", fileURL.String(), counter.n, size)
	}
	sum := hex.EncodeToString(hasher.Sum(nil))

	st, err := c.head(ctx, fileURL)
	if err != nil {
		return 0, "", fmt.Errorf("verifying upload with HEAD: %w", err)
	}
	if !st.exists {
		return 0, "", fmt.Errorf("uploaded file missing on HEAD verification: %s", fileURL.String())
	}
	if st.size != size {
		return 0, "", fmt.Errorf("uploaded size mismatch for %s: remote %d bytes, expected %d", fileURL.String(), st.size, size)
	}
	if remoteSum, ok := parseSHA256ETag(st.etag); ok && remoteSum != sum {
		return 0, "", fmt.Errorf("uploaded checksum mismatch for %s", fileURL.String())
	}
	return size, sum, nil
}

func (c *davClient) getBytes(ctx context.Context, fileURL diskURL, maxBytes int64) ([]byte, error) {
	u := fileURL.endpoint(false)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkNoRedirect(resp); err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, errDAVNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s failed (HTTP %d)", fileURL.String(), resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("remote file %s exceeds %d byte limit", fileURL.String(), maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("remote file %s exceeds %d byte limit", fileURL.String(), maxBytes)
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return nil, fmt.Errorf("truncated response for %s: got %d of %d bytes", fileURL.String(), len(data), resp.ContentLength)
	}
	if remoteSum, ok := parseSHA256ETag(resp.Header.Get("ETag")); ok {
		got := sha256.Sum256(data)
		if hex.EncodeToString(got[:]) != remoteSum {
			return nil, fmt.Errorf("checksum mismatch reading %s", fileURL.String())
		}
	}
	return data, nil
}

func (c *davClient) downloadFile(ctx context.Context, fileURL diskURL, destPath string, maxBytes int64) (int64, error) {
	st, err := c.head(ctx, fileURL)
	if err != nil {
		return 0, err
	}
	if !st.exists {
		return 0, fmt.Errorf("%w: %s", errDAVNotFound, fileURL.String())
	}
	if st.size == 0 {
		return 0, fmt.Errorf("remote archive is empty: %s", fileURL.String())
	}
	if st.size > maxBytes {
		return 0, fmt.Errorf("remote archive %s exceeds %d byte limit", fileURL.String(), maxBytes)
	}

	u := fileURL.endpoint(false)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := checkNoRedirect(resp); err != nil {
		return 0, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return 0, fmt.Errorf("%w: %s", errDAVNotFound, fileURL.String())
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET %s failed (HTTP %d)", fileURL.String(), resp.StatusCode)
	}
	if st.size >= 0 && resp.ContentLength >= 0 && resp.ContentLength != st.size {
		return 0, fmt.Errorf("remote archive size changed during download: HEAD %d vs GET %d", st.size, resp.ContentLength)
	}
	if resp.ContentLength > maxBytes {
		return 0, fmt.Errorf("remote archive %s exceeds %d byte limit", fileURL.String(), maxBytes)
	}
	getETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if st.etag != "" && getETag != "" && st.etag != getETag {
		return 0, fmt.Errorf("remote archive changed during download (ETag mismatch)")
	}

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	ok := false
	defer func() {
		out.Close()
		if !ok {
			_ = os.Remove(destPath)
		}
	}()

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, hasher), io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return 0, err
	}
	if written > maxBytes {
		return 0, fmt.Errorf("downloaded archive exceeded %d byte limit", maxBytes)
	}
	if written == 0 {
		return 0, fmt.Errorf("downloaded archive is empty: %s", fileURL.String())
	}
	if st.size >= 0 && written != st.size {
		return 0, fmt.Errorf("incomplete download for %s: got %d of %d bytes", fileURL.String(), written, st.size)
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		return 0, fmt.Errorf("incomplete download for %s: got %d of %d bytes", fileURL.String(), written, resp.ContentLength)
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	for _, etag := range []string{getETag, st.etag} {
		if remoteSum, matched := parseSHA256ETag(etag); matched && remoteSum != sum {
			return 0, fmt.Errorf("downloaded archive checksum mismatch for %s", fileURL.String())
		}
	}
	if err := out.Sync(); err != nil {
		return 0, err
	}
	if err := out.Close(); err != nil {
		return 0, err
	}
	ok = true
	return written, nil
}

func (c *davClient) deleteFile(ctx context.Context, fileURL diskURL) error {
	u := fileURL.endpoint(false)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if err := checkNoRedirect(resp); err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent, http.StatusNotFound:
		return nil
	default:
		return fmt.Errorf("DELETE %s failed (HTTP %d)", fileURL.String(), resp.StatusCode)
	}
}


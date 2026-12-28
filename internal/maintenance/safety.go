package maintenance

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const defaultUploads = "/var/www/brain-data/uploads"
const envPrefix = "OKBRAINCC_DB_MAINTENANCE_"

type safety struct {
	Database            string `json:"database"`
	Uploads             string `json:"uploadsDirectory"`
	Writers             string `json:"writerServices"`
	DeleteImages        bool   `json:"deleteImages"`
	Downtime            bool   `json:"downtimeAcknowledged"`
	WritersAcknowledged bool   `json:"writersAcknowledged"`
	ExternalReferences  bool   `json:"externalReferencesAcknowledged"`
}

func defaultSafety() safety { return safety{Database: "/var/www/brain/brain.db", Writers: "brain"} }

func (s *safety) UnmarshalJSON(data []byte) error {
	// Audit snapshots predate the uploads setting. Never migrate those snapshots.
	*s = defaultSafety()
	type raw safety
	if string(data) == "null" {
		return errors.New("invalid safety settings")
	}
	return json.Unmarshal(data, (*raw)(s))
}

type configuration struct {
	Host     string `json:"remoteHost"`
	Days     int    `json:"retentionDays"`
	Safety   safety `json:"safety"`
	AfterID  string `json:"imageAfterID"`
	Policy   *int   `json:"imagePolicyVersion,omitempty"`
	Interval *int   `json:"scheduleIntervalMinutes,omitempty"`
	Enabled  *bool  `json:"scheduleEnabled,omitempty"`
}

func (c *configuration) UnmarshalJSON(data []byte) error {
	type raw configuration
	return decodeRequired(data, (*raw)(c), "remoteHost", "retentionDays", "safety")
}

func ptr[T any](v T) *T { return &v }

func (s *Service) freeze(kind runType, confirmed bool) configuration {
	// Ignore old cursors, image-only switches and saved offline permissions.
	v := s.safety
	v.DeleteImages = kind != vacuum
	v.Downtime = kind == vacuum && confirmed
	v.WritersAcknowledged = v.Downtime
	return configuration{Host: s.host, Days: s.schedule.Days, Safety: v, Policy: ptr(3), Interval: ptr(s.schedule.Interval), Enabled: ptr(s.schedule.Enabled)}
}

func (c configuration) imageMode() string {
	if !c.Safety.DeleteImages {
		return "preview"
	}
	if c.Policy != nil && *c.Policy >= 2 {
		return "online-apply"
	}
	return "apply"
}

// sweepKey is retained for legacy audit compatibility only. Swift JSONEncoder
// escapes slashes by default; no cursors are read into new invocations.
func (c configuration) sweepKey() string {
	var scope []string
	if c.Policy != nil {
		scope = append(scope, "image-policy-v"+strconv.Itoa(*c.Policy))
	}
	scope = append(scope, c.Host, c.Safety.Database, c.Safety.Uploads, strconv.Itoa(c.Days), c.imageMode())
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(scope)
	data := bytes.ReplaceAll(bytes.TrimSuffix(b.Bytes(), []byte("\n")), []byte("/"), []byte(`\/`))
	return base64.StdEncoding.EncodeToString(data)
}

func (c configuration) environment() map[string]string {
	flag := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	return map[string]string{
		envPrefix + "REMOTE_HOST": c.Host, envPrefix + "RETENTION_DAYS": strconv.Itoa(c.Days),
		envPrefix + "DATABASE": c.Safety.Database, envPrefix + "UPLOADS_DIRECTORY": c.Safety.Uploads,
		envPrefix + "WRITER_SERVICES": c.Safety.Writers, envPrefix + "DELETE_IMAGES": flag(c.Safety.DeleteImages),
		envPrefix + "DOWNTIME_ACKNOWLEDGED": flag(c.Safety.Downtime), envPrefix + "WRITERS_ACKNOWLEDGED": flag(c.Safety.WritersAcknowledged), envPrefix + "AFTER_ID": c.AfterID,
	}
}

var (
	hostPattern   = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]*@)?[A-Za-z0-9][A-Za-z0-9.-]*$`)
	writerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,100}$`)
)

func validPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.Trim(p, "/") == "" || utf8.RuneCountInString(p) > 1024 || strings.TrimSpace(p) != p || strings.IndexFunc(p, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return false
	}
	for _, component := range strings.Split(p, "/") {
		if component == "." || component == ".." {
			return false
		}
	}
	return true
}

func (c configuration) validate(kind runType) error {
	v := c.Safety
	if !hostPattern.MatchString(c.Host) {
		return errors.New("Use an SSH alias or user@hostname, without options, ports, whitespace or shell syntax.")
	}
	if c.Days < 1 || c.Days > 365 || !validPath(v.Database) || v.Uploads != "" && !validPath(v.Uploads) {
		return errors.New("Use explicit absolute database/uploads paths (no dot components) and 1–365 retention days.")
	}
	if v.DeleteImages && v.Uploads == "" {
		return errors.New("Image cleanup requires an uploads directory. Use the source default or an existing custom storage_root.")
	}
	if kind != vacuum {
		return nil
	}
	services := strings.Fields(v.Writers)
	seen := make(map[string]bool)
	for _, name := range services {
		if len(services) > 20 || seen[name] || !writerPattern.MatchString(name) {
			return errors.New("Enter distinct documented systemd writer service names for manual Vacuum, separated by spaces.")
		}
		seen[name] = true
	}
	if len(services) == 0 || !v.Downtime || !v.WritersAcknowledged {
		return errors.New("Manual Vacuum requires downtime permission and affirmation that ALL app/worker/filesystem writers are controlled by the configured services.")
	}
	return nil
}

// Package backup manages scheduled and manual BackupAgent runs and their history.
package backup

import (
	"crypto/rand"
	"fmt"
	"path/filepath"
	"regexp"
	"time"

	"okbraincc/internal/config"
)

const (
	prodbox         = "prodbox"
	sandbox         = "prodboxSandbox"
	backup          = "backup"
	restore         = "restore"
	automatic       = "automatic"
	manual          = "manual"
	running         = "running"
	success         = "success"
	failed          = "failed"
	stopped         = "stopped"
	timestampLayout = "2006-01-02 15:04:05"
	runLayout       = "2006-01-02-1504"
)

var statusTitles = map[string]string{running: "Running", success: "Succeeded", failed: "Failed", stopped: "Stopped"}
var operationTitles = map[string]string{backup: "Backup", restore: "Restore"}
var validUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0xf) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%X-%X-%X-%X-%X", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type run struct {
	ID         string     `json:"id"`
	SystemID   string     `json:"systemID"`
	Operation  string     `json:"operation"`
	Trigger    string     `json:"trigger"`
	StartedAt  swiftDate  `json:"startedAt"`
	FinishedAt *swiftDate `json:"finishedAt,omitempty"`
	Status     string     `json:"status"`
	ExitCode   *int       `json:"exitCode,omitempty"`
	Detail     string     `json:"detail"`
	Log        string     `json:"log"`
	snapshotID string
}

func (r *run) runSnapshotID() string {
	if r.snapshotID != "" {
		return r.snapshotID
	}
	return r.StartedAt.Format(runLayout)
}

type component struct {
	id, title, path string
	required        bool
	// Empty prefix/suffix denotes a directory rather than a database.
	prefix, suffix string
}

type restoreOption struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	argument string
}

type definition struct {
	id, title, subtitle, image, defaultHost string
	backupScript, restoreScript, root       string
	hour, minute                            int
	components                              []component
	options                                 []restoreOption
}

func definitions(c config.Config) []definition {
	dir := "okbraincc-backups"
	if c.Env == "dev" {
		dir += "-dev"
	}
	root := filepath.Join(c.Home, dir)
	return []definition{
		{id: prodbox, title: "Prodbox", subtitle: "prodbox.local", image: "server.rack", defaultHost: "arunoda@prodbox.local",
			backupScript: "backup-prodbox.sh", restoreScript: "restore-prodbox.sh", root: filepath.Join(root, "prodbox"), hour: 3, minute: 30,
			components: []component{
				{"db", "Database", "data/db/brain.db", true, "brain-", ".db"},
				{"brain-data", "Brain Data", "data/brain-data", true, "", ""},
				{"brain-sandbox", "Sandbox Apps", "data/brain-sandbox/apps", false, "", ""},
				{"brain-sandbox-skills", "Sandbox Skills", "data/brain-sandbox/skills", false, "", ""},
				{"brain-sandbox-upload-images", "Sandbox Images", "data/brain-sandbox/upload-images", false, "", ""},
			},
			options: []restoreOption{
				{"full", "Full Restore", ""},
				{"db", "Database", "--db-only"},
				{"data", "Brain Data", "--data-only"},
				{"sandbox", "Sandbox Apps", "--sandbox-only"},
				{"sandbox-skills", "Sandbox Skills", "--sandbox-skills-only"},
				{"sandbox-images", "Sandbox Images", "--sandbox-images-only"},
			},
		},
		{id: sandbox, title: "Prodbox Sandbox", subtitle: "prodbox-sandbox.local", image: "shippingbox", defaultHost: "arunoda@prodbox-sandbox.local",
			backupScript: "backup-prodbox-sandbox.sh", restoreScript: "restore-prodbox-sandbox.sh", root: filepath.Join(root, "prodbox-sandbox"), hour: 3, minute: 45,
			components: []component{
				{"apps", "Apps", "data/apps", true, "", ""},
				{"upload_images", "Upload Images", "data/upload-images", true, "", ""},
				{"skills", "Skills", "data/skills", true, "", ""},
				{"brain-data", "Brain Data", "data/brain-data", true, "", ""},
			},
			options: []restoreOption{
				{"full", "Full Restore", ""},
				{"apps", "Apps", "--apps-only"},
				{"upload-images", "Upload Images", "--images-only"},
				{"skills", "Skills", "--skills-only"},
				{"brain-data", "Brain Data", "--data-only"},
			}},
	}
}

type componentStatus struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Required   bool    `json:"isRequired"`
	LatestDate *string `json:"latestDate"`
	Count      int     `json:"snapshotCount"`
	Size       string  `json:"size"`
	Current    bool    `json:"isCurrentToday"`
	Path       string  `json:"path"`
}

type systemStatus struct {
	exists, current bool
	completion      time.Time
	components      []componentStatus
	errors          []string
	logs            logTails
}

type page struct {
	status   systemStatus
	dates    []string
	restores []*run
}

type details struct {
	log        string
	components []componentStatus
}

type manifestComponent struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Path   string `json:"relative_path"`
	Size   string `json:"size"`
	Exists bool   `json:"exists"`
}

type manifest struct {
	System     string              `json:"system"`
	RunID      string              `json:"run_id"`
	Status     string              `json:"status"`
	StartedAt  string              `json:"started_at"`
	FinishedAt string              `json:"finished_at"`
	Host       string              `json:"remote_host"`
	ZipFile    string              `json:"zip_file"`
	ZipSize    int64               `json:"zip_size_bytes"`
	Components []manifestComponent `json:"components"`
	BackupLog  string              `json:"backup_log_tail"`
	Stdout     string              `json:"stdout_log_tail"`
	Stderr     string              `json:"stderr_log_tail"`
}

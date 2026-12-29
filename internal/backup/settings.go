// Package backup saves everything an installation consists of into one
// encrypted file, by a schedule or on request, and can send it to an object
// storage. It runs in its own container: the web panel, which can be reached
// from outside, neither needs nor gets access to the keys of the other services.
package backup

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Settings are chosen in the panel.
type Settings struct {
	Enabled    bool   `json:"enabled"`
	Weekly     bool   `json:"weekly"`
	Weekday    int    `json:"weekday"`    // 0 is Sunday
	Time       string `json:"time"`       // 15:04 in the time zone of the reports
	Keep       int    `json:"keep"`       // number of files on this server
	Passphrase string `json:"passphrase"` // sealed
	Remote     Remote `json:"remote"`
}

// Remote is a bucket of an object storage that speaks the protocol of S3.
type Remote struct {
	Enabled   bool   `json:"enabled"`
	Endpoint  string `json:"endpoint"` // https://s3.example.com
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Folder    string `json:"folder"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"` // sealed
	Keep      int    `json:"keep"`
}

func Defaults() Settings {
	return Settings{Time: "04:00", Keep: 7, Remote: Remote{Region: "us-east-1", Keep: 30}}
}

// MinPassphrase is the least length in characters.
const MinPassphrase = 12

var (
	bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	folderRE = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	regionRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`)
)

func (s *Settings) Validate() error {
	if _, err := time.Parse("15:04", s.Time); err != nil || s.Weekday < 0 || s.Weekday > 6 {
		return errors.New("invalid time of the backup")
	}
	if s.Keep < 1 || s.Keep > 365 || s.Remote.Keep < 1 || s.Remote.Keep > 1000 {
		return errors.New("the number of backups to keep is out of range")
	}
	if s.Passphrase == "" && (s.Enabled || s.Remote.Enabled) {
		return errors.New("choose a passphrase for the backups first")
	}
	r := &s.Remote
	r.Endpoint, r.Folder = strings.TrimRight(r.Endpoint, "/"), strings.Trim(r.Folder, "/")
	if !r.Enabled {
		return nil
	}
	u, err := url.Parse(r.Endpoint)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" {
		return errors.New("the address of the storage must look like https://s3.example.com")
	}
	if !bucketRE.MatchString(r.Bucket) || !regionRE.MatchString(r.Region) || r.Folder != "" && !folderRE.MatchString(r.Folder) || strings.Contains(r.Folder, "..") {
		return errors.New("invalid name of the bucket, region or folder")
	}
	if r.AccessKey == "" || r.SecretKey == "" {
		return errors.New("the storage needs an access key and a secret key")
	}
	return nil
}

// last is the latest scheduled time that is not after now.
func (s *Settings) last(now time.Time, loc *time.Location) time.Time {
	at, _ := time.Parse("15:04", s.Time)
	now = now.In(loc)
	for back := 0; ; back++ {
		t := time.Date(now.Year(), now.Month(), now.Day()-back, at.Hour(), at.Minute(), 0, 0, loc)
		if !t.After(now) && (!s.Weekly || int(t.Weekday()) == s.Weekday) {
			return t
		}
	}
}

// Next is the first scheduled time after now.
func (s *Settings) Next(now time.Time, loc *time.Location) time.Time {
	at, _ := time.Parse("15:04", s.Time)
	now = now.In(loc)
	for ahead := 0; ; ahead++ {
		t := time.Date(now.Year(), now.Month(), now.Day()+ahead, at.Hour(), at.Minute(), 0, 0, loc)
		if t.After(now) && (!s.Weekly || int(t.Weekday()) == s.Weekday) {
			return t
		}
	}
}

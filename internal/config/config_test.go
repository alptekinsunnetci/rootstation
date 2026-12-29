package config

import (
	"strings"
	"testing"
)

func TestSnapshotValidation(t *testing.T) {
	ok := `{"stations":[{"id":"radyo1","source_password_hash":"","mounts":[
		{"name":"canli","aliases":["radyo1","r1","radyo1_canli"],"fallback_mount":"yedek"},{"name":"yedek"}]}]}`
	s, err := ParseSnapshot([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if s.Stations[0].Name != "radyo1" || s.Stations[0].MetadataCharset != "windows-1254" || s.Limits.AccessLogDays != 7 {
		t.Fatalf("%+v", s)
	}
	for want, in := range map[string]string{
		"station id":          `{"stations":[{"id":"Radyo 1"}]}`,
		"admin":               `{"stations":[{"id":"admin"}]}`,
		"twice":               `{"stations":[{"id":"a"},{"id":"a"}]}`,
		"already used":        `{"stations":[{"id":"a","mounts":[{"name":"m","aliases":["b"]}]},{"id":"b"}]}`,
		"used by mount a/m":   `{"stations":[{"id":"b","mounts":[{"name":"m","aliases":["a_m"]}]},{"id":"a","mounts":[{"name":"m"}]}]}`,
		"not another mount":   `{"stations":[{"id":"a","mounts":[{"name":"m","fallback_mount":"m"}]}]}`,
		"relative path":       `{"stations":[{"id":"a","mounts":[{"name":"m","fallback_file":"../../etc/passwd"}]}]}`,
		"argon2id":            `{"stations":[{"id":"a","source_password_hash":"plain"}]}`,
		"unknown field":       `{"stationz":[]}`,
		"unknown charset":     `{"stations":[{"id":"a","metadata_charset":"ebcdic"}]}`,
		"data after the JSON": `{} {}`,
	} {
		if _, err := ParseSnapshot([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

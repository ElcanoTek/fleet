package config

import (
	"strings"
	"testing"
	"time"
)

// The download retention sweep ships off: a fresh install, and an upgraded
// one that sets nothing, removes no downloaded file.
func TestLoad_DownloadRetentionDefaultsOff(t *testing.T) {
	isolateEnv(t)
	chdir(t, t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DownloadRetentionDays != 0 || cfg.DownloadRetention() != 0 {
		t.Errorf("default = %d days (%v), want off", cfg.DownloadRetentionDays, cfg.DownloadRetention())
	}
	if len(cfg.DownloadRefetchableHosts) != 0 {
		t.Errorf("default hosts = %v, want none", cfg.DownloadRefetchableHosts)
	}
}

func TestLoad_DownloadRetentionParses(t *testing.T) {
	isolateEnv(t)
	chdir(t, t.TempDir())
	t.Setenv("FLEET_DOWNLOAD_RETENTION_DAYS", "14")
	t.Setenv("FLEET_DOWNLOAD_REFETCHABLE_HOSTS", " Archive.Example.com , *.reports.example.com,,archive.example.com ")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DownloadRetentionDays != 14 || cfg.DownloadRetention() != 14*24*time.Hour {
		t.Errorf("retention = %d days (%v)", cfg.DownloadRetentionDays, cfg.DownloadRetention())
	}
	if got := strings.Join(cfg.DownloadRefetchableHosts, "|"); got != "archive.example.com|*.reports.example.com" {
		t.Errorf("hosts = %q", got)
	}
}

func TestLoad_DownloadRetentionZeroIsTheOffSwitch(t *testing.T) {
	isolateEnv(t)
	chdir(t, t.TempDir())
	t.Setenv("FLEET_DOWNLOAD_RETENTION_DAYS", "0")
	t.Setenv("FLEET_DOWNLOAD_REFETCHABLE_HOSTS", "archive.example.com")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DownloadRetention() != 0 {
		t.Errorf("0 days must turn the sweep off, got %v", cfg.DownloadRetention())
	}
	if (&Config{DownloadRetentionDays: -3}).DownloadRetention() != 0 || (*Config)(nil).DownloadRetention() != 0 {
		t.Error("a negative or missing setting must never become a retention window")
	}
}

func TestLoad_DownloadRetentionMalformedIsFatal(t *testing.T) {
	cases := map[string][]string{
		"FLEET_DOWNLOAD_RETENTION_DAYS": {"-1", "two weeks", "1.5"},
		// No "every host" pattern, no URL, port, path or single label: each
		// would expire files that cannot be fetched again, or match nothing.
		"FLEET_DOWNLOAD_REFETCHABLE_HOSTS": {
			"*", "*.", "*.com", "com", "localhost", "https://archive.example.com", "archive.example.com:443",
			"archive.example.com/reports", "archive.*.example.com", "*archive.example.com", "archive..example.com",
			"-archive.example.com", "archive.example.com, *", "archive example.com", "archive_1.example.com",
		},
	}
	for envKey, values := range cases {
		for _, bad := range values {
			t.Run(envKey+"="+bad, func(t *testing.T) {
				isolateEnv(t)
				chdir(t, t.TempDir())
				t.Setenv(envKey, bad)
				if _, err := Load(""); err == nil {
					t.Fatalf("Load with %s=%q: want an error", envKey, bad)
				}
			})
		}
	}
}

func TestParseDownloadHostPatterns(t *testing.T) {
	got, err := ParseDownloadHostPatterns("")
	if err != nil || got != nil {
		t.Errorf("empty: %v %v", got, err)
	}
	got, err = ParseDownloadHostPatterns("a.example.com,*.b.example.com, A.EXAMPLE.COM")
	if err != nil || strings.Join(got, "|") != "a.example.com|*.b.example.com" {
		t.Errorf("got %v %v", got, err)
	}
}

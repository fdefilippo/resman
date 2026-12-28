package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var reportKeys = []string{
	"REPORT_ALLOWED_GROUPS", "REPORT_BIND_HOST", "REPORT_BIND_PORT",
	"REPORT_TLS_CERT_FILE", "REPORT_TLS_KEY_FILE",
}

func loadReportFixture(t *testing.T, content string) (*Config, error) {
	t.Helper()
	for _, key := range reportKeys {
		unsetEnvForTest(t, key)
	}
	path := filepath.Join(t.TempDir(), "resman.conf")
	writeConfigFixture(t, path, content)
	return LoadAndValidate(path)
}

func TestReportConfiguration(t *testing.T) {
	defaults := ReportConfig{
		AllowedGroups: []string{},
		BindHost:      "127.0.0.1",
		BindPort:      1975,
		CertFile:      "/etc/resman/report/tls/server.crt",
		KeyFile:       "/etc/resman/report/tls/server.key",
	}
	with := func(change func(*ReportConfig)) ReportConfig {
		changed := defaults
		change(&changed)
		return changed
	}
	groups := func(names ...string) ReportConfig {
		return with(func(report *ReportConfig) { report.AllowedGroups = names })
	}
	tests := []struct {
		name    string
		content string
		want    ReportConfig
		wantErr string
	}{
		{name: "defaults", want: defaults},
		{name: "empty groups", content: "REPORT_ALLOWED_GROUPS=", want: defaults},
		{name: "blank groups", content: `REPORT_ALLOWED_GROUPS="  "`, want: defaults},
		{name: "sorted and unique", content: `REPORT_ALLOWED_GROUPS=" wheel, resman-report,wheel "`, want: groups("resman-report", "wheel")},
		{name: "unknown group loads", content: "REPORT_ALLOWED_GROUPS=no-such-group-here", want: groups("no-such-group-here")},
		{name: "interior space", content: "REPORT_ALLOWED_GROUPS=domain users", want: groups("domain users")},
		{name: "domain prefix", content: `REPORT_ALLOWED_GROUPS=DOMAIN\group`, want: groups(`DOMAIN\group`)},
		{name: "domain suffix", content: "REPORT_ALLOWED_GROUPS=group@example.org", want: groups("group@example.org")},
		{name: "interior tab", content: "REPORT_ALLOWED_GROUPS=domain\tusers", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "leading tab", content: "REPORT_ALLOWED_GROUPS=wheel,\tstaff", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "no-break space", content: "REPORT_ALLOWED_GROUPS=domain\u00a0users", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "colon", content: "REPORT_ALLOWED_GROUPS=a:b", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "slash", content: "REPORT_ALLOWED_GROUPS=a/b", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "control character", content: "REPORT_ALLOWED_GROUPS=a\x01b", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "invalid UTF-8", content: "REPORT_ALLOWED_GROUPS=a\xffb", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "empty entry", content: "REPORT_ALLOWED_GROUPS=wheel,,staff", wantErr: "REPORT_ALLOWED_GROUPS"},
		{name: "lowest port", content: "REPORT_BIND_PORT=1024", want: with(func(report *ReportConfig) { report.BindPort = 1024 })},
		{name: "highest port", content: "REPORT_BIND_PORT=65535", want: with(func(report *ReportConfig) { report.BindPort = 65535 })},
		{name: "privileged port", content: "REPORT_BIND_PORT=1023", wantErr: "REPORT_BIND_PORT"},
		{name: "port out of range", content: "REPORT_BIND_PORT=65536", wantErr: "REPORT_BIND_PORT"},
		{name: "explicit host", content: "REPORT_BIND_HOST=::1", want: with(func(report *ReportConfig) { report.BindHost = "::1" })},
		{name: "empty host is not a wildcard", content: "REPORT_BIND_HOST=", wantErr: "REPORT_BIND_HOST"},
		{name: "relative certificate", content: "REPORT_TLS_CERT_FILE=tls/server.crt", wantErr: "REPORT_TLS_CERT_FILE"},
		{name: "unclean certificate", content: "REPORT_TLS_CERT_FILE=/etc/../server.crt", wantErr: "REPORT_TLS_CERT_FILE"},
		{name: "empty key", content: "REPORT_TLS_KEY_FILE=", wantErr: "REPORT_TLS_KEY_FILE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadReportFixture(t, tt.content+"\n")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("LoadAndValidate() error = %v, want one naming %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadAndValidate() error = %v", err)
			}
			got := cfg.ReportConfig()
			if !slices.Equal(got.AllowedGroups, tt.want.AllowedGroups) || got.BindHost != tt.want.BindHost ||
				got.BindPort != tt.want.BindPort || got.CertFile != tt.want.CertFile || got.KeyFile != tt.want.KeyFile {
				t.Fatalf("ReportConfig() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestReportConfigurationFollowsEnvironmentPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resman.conf")
	writeConfigFixture(t, path, "REPORT_ALLOWED_GROUPS=wheel\n")
	t.Setenv("REPORT_ALLOWED_GROUPS", "staff")
	cfg, err := LoadAndValidate(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReportConfig().AllowedGroups; !slices.Equal(got, []string{"staff"}) {
		t.Fatalf("groups = %q, want the environment override", got)
	}
}

func TestReportConfigIsDetached(t *testing.T) {
	cfg, err := loadReportFixture(t, "REPORT_ALLOWED_GROUPS=staff,wheel\n")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ReportConfig().AllowedGroups[0] = "root"
	if got := cfg.ReportConfig().AllowedGroups; !slices.Equal(got, []string{"staff", "wheel"}) {
		t.Fatalf("a caller changed the effective groups to %q", got)
	}
}

func TestReportConfigurationLifecycle(t *testing.T) {
	for _, key := range reportKeys {
		want := LifecycleRestartRequired
		if key == "REPORT_ALLOWED_GROUPS" {
			want = LifecycleDynamic
		}
		if got, ok := LifecycleForField(key); !ok || got != want {
			t.Errorf("%s lifecycle = %q, %v; want %q", key, got, ok, want)
		}
	}
}

func TestReportGroupsAreNotEditable(t *testing.T) {
	if err := ValidatePublicFieldValue("REPORT_ALLOWED_GROUPS", "wheel"); err == nil || !strings.Contains(err.Error(), "not editable") {
		t.Fatalf("ValidatePublicFieldValue() error = %v, want a non-editable refusal", err)
	}
	contract, ok := publicFieldContractByKey("REPORT_ALLOWED_GROUPS")
	if !ok || contract.EmptyOrDisabledMeaning != "Empty disables the report socket and admits nobody." {
		t.Fatalf("contract = %+v, %v", contract, ok)
	}
}

func TestReportTLSMigration(t *testing.T) {
	for _, tt := range []struct{ name, dir, want string }{
		{"previous defaults", "/etc/resman-report/tls", "/etc/resman/report/tls"},
		{"custom paths", "/etc/my-ca", "/etc/my-ca"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{ReportTLSCertFile: tt.dir + "/server.crt", ReportTLSKeyFile: tt.dir + "/server.key"}
			got := cfg.ReportConfig()
			if got.CertFile != tt.want+"/server.crt" || got.KeyFile != tt.want+"/server.key" || cfg.ReportTLSKeyFile != tt.dir+"/server.key" {
				t.Fatalf("unexpected migration result: %+v", got)
			}
		})
	}
}

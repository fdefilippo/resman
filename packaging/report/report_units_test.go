package report

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
)

const (
	webUnit    = "resman-report.service"
	authSocket = "resman-report-auth.socket"
	authUnit   = "resman-report-auth@.service"
)

type directive struct {
	section, key, value string
}

func TestReportUnits(t *testing.T) {
	tests := []struct {
		unit string
		want []directive
	}{
		{unit: webUnit, want: []directive{
			{"Unit", "StartLimitIntervalSec", "0"},
			{"Unit", "Wants", authSocket},
			{"Service", "Type", "notify"},
			{"Service", "User", "resman-report"},
			{"Service", "ExecStart", "/usr/bin/resman-report serve"},
			{"Service", "Restart", "on-failure"},
			{"Service", "RestartSec", "10"},
			{"Service", "RestartPreventExitStatus", "78"},
			{"Service", "CapabilityBoundingSet", ""},
			{"Service", "NoNewPrivileges", "yes"},
			{"Service", "ProtectSystem", "strict"},
			{"Service", "InaccessiblePaths", "-/etc/resman -/var/lib/resman"},
			{"Service", "RestrictAddressFamilies", "AF_UNIX AF_INET AF_INET6"},
			{"Service", "LimitNOFILE", "512"},
			{"Service", "MemoryMax", "256M"},
		}},
		{unit: authSocket, want: []directive{
			{"Socket", "ListenStream", authcheck.SocketPath},
			{"Socket", "Accept", "yes"},
			{"Socket", "SocketUser", "resman-report"},
			{"Socket", "SocketMode", "0600"},
			{"Socket", "MaxConnections", "8"},
			{"Socket", "TriggerLimitIntervalSec", "0"},
		}},
		{unit: authUnit, want: []directive{
			{"Unit", "CollectMode", "inactive-or-failed"},
			{"Service", "ExecStart", "/usr/bin/resman-report authenticate"},
			{"Service", "StandardInput", "socket"},
			{"Service", "StandardOutput", "journal"},
			{"Service", "StandardError", "journal"},
			{"Service", "RuntimeMaxSec", "30"},
			{"Service", "RestrictAddressFamilies", "AF_UNIX AF_NETLINK AF_INET AF_INET6"},
			{"Service", "CapabilityBoundingSet", "CAP_DAC_OVERRIDE CAP_CHOWN CAP_AUDIT_WRITE"},
			// Stricter values would make the directory of pam_faillock read-only,
			// and the module then counts no failure and says nothing.
			{"Service", "ProtectSystem", "full"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.unit, func(t *testing.T) {
			directives := readUnit(t, tt.unit)
			for _, want := range tt.want {
				if got := values(directives, want.section, want.key); !slices.Equal(got, []string{want.value}) {
					t.Errorf("%s.%s values = %q, want exactly %q", want.section, want.key, got, want.value)
				}
			}
			for _, d := range directives {
				// The daemon creates /run/resman-report, possibly after these units start.
				if d.key == "RuntimeDirectory" || strings.Contains(d.value, "/run/resman-report/") {
					t.Errorf("%s=%s claims the directory of the daemon", d.key, d.value)
				}
				if slices.Contains(strings.Fields(d.value), "resman.service") && d.key != "After" {
					t.Errorf("%s=%s: the report may only be ordered after the daemon", d.key, d.value)
				}
			}
		})
	}

	after := strings.Join(values(readUnit(t, webUnit), "Unit", "After"), " ")
	for _, unit := range []string{"resman.service", authSocket} {
		if !slices.Contains(strings.Fields(after), unit) {
			t.Errorf("%s is not ordered after %s: %q", webUnit, unit, after)
		}
	}
}

// Rule 12: every retained capability names the call that needs it.
func TestReportCapabilitiesAreExplained(t *testing.T) {
	content := readText(t, authUnit)
	set := values(readUnit(t, authUnit), "Service", "CapabilityBoundingSet")
	if len(set) != 1 || set[0] == "" {
		t.Fatalf("capability sets = %q, want one that is not empty", set)
	}
	for _, capability := range strings.Fields(set[0]) {
		explained := 0
		for line := range strings.Lines(content) {
			comment, isComment := strings.CutPrefix(line, "#   "+capability+" ")
			if isComment && strings.TrimSpace(comment) != "" {
				explained++
			}
		}
		if explained != 1 {
			t.Errorf("%s has %d explanations, want 1", capability, explained)
		}
	}
}

func TestReportPAMFiles(t *testing.T) {
	login := []struct {
		path string
		want []string
	}{
		{"pam/el/resman-report", []string{"auth include password-auth", "account include password-auth"}},
		{"pam/debian/resman-report", []string{"@include common-auth", "@include common-account"}},
	}
	for _, tt := range login {
		t.Run(tt.path, func(t *testing.T) {
			if got := pamLines(t, tt.path); !slices.Equal(got, tt.want) {
				t.Errorf("active lines = %q, want %q", got, tt.want)
			}
		})
	}

	for _, path := range []string{"pam/el/resman-report-recheck", "pam/debian/resman-report-recheck"} {
		t.Run(path, func(t *testing.T) {
			if strings.Contains(readText(t, path), "pam_faillock") {
				t.Error("the recheck names pam_faillock, which clears its failure count during account management")
			}
			lines := pamLines(t, path)
			if len(lines) == 0 {
				t.Fatal("no active line")
			}
			for _, line := range lines {
				if kind := strings.Fields(line)[0]; strings.TrimPrefix(kind, "-") != "account" {
					t.Errorf("%q is not an account line", line)
				}
				// The shared stacks of both distributions can contain pam_faillock.
				if strings.Contains(line, "include") || strings.Contains(line, "substack") {
					t.Errorf("%q brings in a stack that can contain pam_faillock", line)
				}
			}
			if !strings.HasSuffix(lines[0], " pam_unix.so") || !strings.HasPrefix(lines[0], "account required ") {
				t.Errorf("the first line is %q, want the required check of pam_unix", lines[0])
			}
		})
	}
}

// The RPM creates the account in a scriptlet, because the group must exist before the
// files are unpacked, and Debian from the sysusers file. Both must create the same one.
func TestReportSystemUser(t *testing.T) {
	const want = `u resman-report - "ResMan report service"`
	var lines []string
	for line := range strings.Lines(readText(t, "resman-report.sysusers")) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if !slices.Equal(lines, []string{want}) {
		t.Errorf("sysusers lines = %q, want %q", lines, want)
	}
	spec := readText(t, "../rpm/resman.spec")
	for _, required := range []string{
		"groupadd -r resman-report",
		`useradd -r -M -g resman-report -d / -s /sbin/nologin -c "ResMan report service" resman-report`,
	} {
		if !strings.Contains(spec, required) {
			t.Errorf("the RPM spec lacks %q", required)
		}
	}
	_, sections, _ := strings.Cut(spec, "%package -n resman-report\n")
	sections, _, _ = strings.Cut(sections, "%changelog")
	if !strings.Contains(sections, "\n%pre -n resman-report\n") || strings.Contains(sections, "%if") {
		t.Error("the account is not created before unpacking on every Enterprise Linux release")
	}
}

// pamLines returns the active lines with single spaces.
func pamLines(t *testing.T, path string) []string {
	t.Helper()
	var lines []string
	for line := range strings.Lines(readText(t, path)) {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.Contains(line, "pam_rootok") {
			t.Errorf("%s: %q accepts everyone, because the service runs as root", path, line)
		}
		lines = append(lines, line)
	}
	return lines
}

func readUnit(t *testing.T, name string) []directive {
	t.Helper()
	var directives []directive
	section := ""
	for line := range strings.Lines(readText(t, name)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = strings.Trim(line, "[]")
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			t.Fatalf("%s: %q is not a directive", name, line)
		}
		directives = append(directives, directive{section, key, value})
	}
	return directives
}

func values(directives []directive, section, key string) []string {
	var found []string
	for _, d := range directives {
		if d.section == section && d.key == key {
			found = append(found, d.value)
		}
	}
	return found
}

func readText(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

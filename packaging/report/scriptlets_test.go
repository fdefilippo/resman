package report

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const bothUnits = authSocket + " " + webUnit

// runMaintainerScript runs a Debian script on a host with systemd and returns the
// commands that it calls, one per line.
func runMaintainerScript(t *testing.T, name string, args ...string) []string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	stub := "#!/bin/sh\necho \"${0##*/} $*\" >>'" + calls + "'\n"
	for _, command := range []string{"systemctl", "deb-systemd-helper", "deb-systemd-invoke", "systemd-sysusers", "chown", "chmod"} {
		if err := os.WriteFile(filepath.Join(dir, command), []byte(stub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The script must act as on a booted host with deb-systemd-helper, wherever the test runs.
	content := strings.NewReplacer("/run/systemd/system", dir, "/usr/bin/deb-systemd-helper", dir+"/deb-systemd-helper").
		Replace(readText(t, filepath.Join("deb", name)))
	command := exec.Command("/bin/sh", append([]string{"-c", content, name}, args...)...)
	command.Env = []string{"PATH=" + dir}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, output)
	}
	recorded, err := os.ReadFile(calls)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(recorded)), "\n")
}

func TestReportDebianMaintainerScripts(t *testing.T) {
	configure := []string{
		"systemd-sysusers resman-report.conf",
		"chown root:resman-report /etc/resman-report/tls",
		"chmod 0750 /etc/resman-report/tls",
		"deb-systemd-helper unmask " + authSocket,
		"deb-systemd-helper update-state " + authSocket,
		"deb-systemd-helper unmask " + webUnit,
		"deb-systemd-helper update-state " + webUnit,
		"systemctl --system daemon-reload",
	}
	tests := []struct {
		name, script string
		args, want   []string
	}{
		{name: "fresh installation starts nothing", script: "postinst", args: []string{"configure", ""}, want: configure},
		{name: "upgrade restarts active units", script: "postinst", args: []string{"configure", "1.43.0-1"},
			want: append(slices.Clone(configure), "deb-systemd-invoke try-restart "+bothUnits)},
		{name: "upgrade stops nothing", script: "prerm", args: []string{"upgrade", "1.43.0-2"}},
		{name: "removal stops both units", script: "prerm", args: []string{"remove"},
			want: []string{"deb-systemd-invoke stop " + webUnit + " " + authSocket}},
		{name: "removal", script: "postrm", args: []string{"remove"}, want: []string{"systemctl --system daemon-reload"}},
		{name: "purge", script: "postrm", args: []string{"purge"},
			want: []string{"deb-systemd-helper purge " + authSocket, "deb-systemd-helper purge " + webUnit}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runMaintainerScript(t, tt.script, tt.args...); !slices.Equal(got, tt.want) {
				t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// The macros of the distribution enable and start nothing at installation, because the
// presets of Enterprise Linux disable every unit, and restart only active units.
func TestReportRPMScriptlets(t *testing.T) {
	spec, _, _ := strings.Cut(readText(t, "../rpm/resman.spec"), "%changelog")
	for section, macro := range map[string]string{
		"%post":   "%systemd_post",
		"%preun":  "%systemd_preun",
		"%postun": "%systemd_postun_with_restart",
	} {
		_, body, found := strings.Cut(spec, section+" -n resman-report\n")
		if !found {
			t.Errorf("the spec has no %s section for resman-report", section)
			continue
		}
		body, _, _ = strings.Cut(body, "\n\n")
		if want := macro + " " + bothUnits; strings.TrimSpace(body) != want {
			t.Errorf("%s runs %q, want only %q", section, body, want)
		}
	}
}

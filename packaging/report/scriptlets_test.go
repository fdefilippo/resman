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
	stub := "#!/bin/sh\necho \"${0##*/}${*:+ $*}\" >>'" + calls + "'\n"
	for _, command := range []string{"systemctl", "deb-systemd-helper", "deb-systemd-invoke", "systemd-sysusers", "install", "chmod", "dpkg", "dpkg-maintscript-helper", "setup-report-tls"} {
		if err := os.WriteFile(filepath.Join(dir, command), []byte(stub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The script must act as on a booted host with deb-systemd-helper, wherever the test runs.
	content := strings.NewReplacer("/run/systemd/system", dir, "/usr/bin/deb-systemd-helper", dir+"/deb-systemd-helper", "/usr/lib/resman/setup-report-tls", dir+"/setup-report-tls", "/var/log/resman.log", dir+"/log").
		Replace(readText(t, filepath.Join("../deb", name)))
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
	callsMade := strings.Split(strings.TrimSpace(string(recorded)), "\n")
	return slices.DeleteFunc(callsMade, func(call string) bool {
		return strings.HasPrefix(call, "install ") || strings.HasPrefix(call, "chmod ")
	})
}

func TestReportDebianMaintainerScripts(t *testing.T) {
	// Each of the three scripts must remove the file of the former repeated PAM check.
	removed := func(args string) string {
		return "dpkg-maintscript-helper rm_conffile /etc/pam.d/resman-report-recheck 1.47.3-1~ resman -- " + args
	}
	configure := []string{
		"systemd-sysusers resman.conf",
		"setup-report-tls",
		"deb-systemd-helper update-state " + webUnit,
		"deb-systemd-helper update-state " + authSocket,
		"deb-systemd-helper unmask resman.service",
		"deb-systemd-helper update-state resman.service",
		"systemctl --system daemon-reload",
	}
	tests := []struct {
		name, script string
		args, want   []string
	}{
		{name: "fresh installation starts nothing", script: "postinst", args: []string{"configure", ""}, want: slices.Insert(slices.Clone(configure), 0, removed("configure "))},
		{name: "upgrade restarts active units", script: "postinst", args: []string{"configure", "1.43.0-1"},
			want: append(slices.Insert(slices.Clone(configure), 0, removed("configure 1.43.0-1")), "deb-systemd-invoke try-restart resman.service "+bothUnits,
				"dpkg --compare-versions 1.43.0-1 lt 1.45.0", "systemctl is-enabled --quiet "+webUnit, "deb-systemd-invoke start "+webUnit)},
		{name: "upgrade removes the former PAM file", script: "preinst", args: []string{"upgrade", "1.47.2-1"}, want: []string{removed("upgrade 1.47.2-1")}},
		{name: "upgrade stops nothing", script: "prerm", args: []string{"upgrade", "1.43.0-2"}},
		{name: "removal stops both units", script: "prerm", args: []string{"remove"},
			want: []string{"deb-systemd-invoke stop " + webUnit + " " + authSocket + " resman.service"}},
		{name: "removal", script: "postrm", args: []string{"remove"}, want: []string{removed("remove"), "systemctl --system daemon-reload"}},
		{name: "purge", script: "postrm", args: []string{"purge"},
			want: []string{removed("purge"), "deb-systemd-helper purge resman.service", "deb-systemd-helper purge " + webUnit, "deb-systemd-helper purge " + authSocket}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runMaintainerScript(t, tt.script, tt.args...); !slices.Equal(got, tt.want) {
				t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

func TestReportRPMScriptlets(t *testing.T) {
	spec, _, _ := strings.Cut(readText(t, "../rpm/resman.spec"), "%changelog")
	for _, line := range []string{"%systemd_post resman.service\n", "%systemd_preun resman.service " + bothUnits, "%systemd_postun_with_restart resman.service " + bothUnits, "/usr/lib/resman/setup-report-tls ||", "systemctl is-active --quiet " + webUnit, "systemctl is-enabled --quiet " + webUnit} {
		if !strings.Contains(spec, line) {
			t.Errorf("missing scriptlet %q", line)
		}
	}
	if strings.Contains(spec, "%systemd_post resman-report") {
		t.Error("the installation must not apply system presets to the report")
	}
}

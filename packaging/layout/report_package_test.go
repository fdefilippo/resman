package layout

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const reportFixtureVersion = "9.9.9"

// debFixture is an unpacked package that the preparation scripts made.
type debFixture struct {
	dir string
}

func newDebFixture(t *testing.T, script string) debFixture {
	t.Helper()
	root := repositoryRoot(t)
	dir := filepath.Join(t.TempDir(), "package")
	// Any dynamic program will do: the scripts only derive its library packages.
	command := exec.Command("sh", filepath.Join(root, script), "/bin/true", reportFixtureVersion, "7", runtime.GOARCH, dir, "/bin/true")
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", script, err, output)
	}
	return debFixture{dir}
}

func (f debFixture) replace(t *testing.T, name, old, replacement string) {
	t.Helper()
	path := filepath.Join(f.dir, name)
	content := readTextFile(t, path)
	if !strings.Contains(content, old) {
		t.Fatalf("%s lacks %q", name, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(content, old, replacement, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f debFixture) verify(t *testing.T) (string, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "package.deb")
	if output, err := exec.Command("dpkg-deb", "--build", "--root-owner-group", f.dir, file).CombinedOutput(); err != nil {
		t.Fatalf("dpkg-deb: %v\n%s", err, output)
	}
	output, err := exec.Command("sh", filepath.Join(repositoryRoot(t), "packaging/layout/verify-package-layout.sh"), file).CombinedOutput()
	return string(output), err
}

func TestUnifiedPackageLayout(t *testing.T) {
	for _, tool := range []string{"dpkg-deb", "dpkg-shlibdeps"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	tests := []struct {
		name   string
		change func(*testing.T, debFixture)
		want   string
	}{
		{name: "complete"},
		{name: "missing report", want: "/usr/bin/resman-report -rwxr-xr-x", change: func(t *testing.T, f debFixture) {
			if err := os.Remove(filepath.Join(f.dir, "usr/bin/resman-report")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing ACL support", want: "missing report dependency: acl", change: func(t *testing.T, f debFixture) {
			f.replace(t, "DEBIAN/control", ", acl, ", ", ")
		}},
		{name: "readable TLS directory", want: "/etc/resman/report/tls drwx------", change: func(t *testing.T, f debFixture) {
			if err := os.Chmod(filepath.Join(f.dir, "etc/resman/report/tls"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "shipped credentials", want: "/etc/resman/report/tls/", change: func(t *testing.T, f debFixture) {
			if err := os.WriteFile(filepath.Join(f.dir, "etc/resman/report/tls/server.key"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newDebFixture(t, "packaging/deb/prepare-package.sh")
			if tt.change != nil {
				tt.change(t, fixture)
			}
			output, err := fixture.verify(t)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("the package was refused: %v\n%s", err, output)
				}
				return
			}
			if err == nil || !strings.Contains(output, tt.want) {
				t.Fatalf("error = %v, want one that names %q; output:\n%s", err, tt.want, output)
			}
		})
	}
}

func TestUnifiedReportPackages(t *testing.T) {
	spec, _, _ := strings.Cut(readTextFile(t, filepath.Join(repositoryRoot(t), "packaging/rpm/resman.spec")), "%changelog")
	if strings.Contains(spec, "%package") || strings.Count(spec, "%files") != 1 {
		t.Error("expected a single binary RPM")
	}
	for _, want := range []string{
		"License: GPLv3 and MIT and BSD and ASL 2.0 and 0BSD",
		"Obsoletes: resman-report < 1.45.0",
		"%verifyscript",
		"verify_report_acl /etc/resman 710 --x",
		"verify_report_acl /etc/resman/report 750 r-x",
		"verify_report_acl /etc/resman/report/tls 750 r-x",
		"Provides: resman-report = %{version}-%{release}",
		"%config(noreplace) %{_sysconfdir}/pam.d/resman-report\n",
		"%config(noreplace) %{_sysconfdir}/pam.d/resman-report-recheck\n",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("missing RPM contract %q", want)
		}
	}
	control := readTextFile(t, filepath.Join(repositoryRoot(t), "packaging/deb/control.in"))
	for _, field := range []string{"Breaks: resman-report (<< 1.45.0)", "Replaces: resman-report (<< 1.45.0)", "Provides: resman-report (= @VERSION@)"} {
		if !strings.Contains(control, field) {
			t.Errorf("missing Debian contract %q", field)
		}
	}
}

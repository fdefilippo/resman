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
	command := exec.Command("sh", filepath.Join(root, script), "/bin/true", reportFixtureVersion, "7", runtime.GOARCH, dir)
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

// Rule 22: the layout check keeps the report and PAM out of the resman package.
func TestPackageLayoutKeepsTheReportApart(t *testing.T) {
	for _, tool := range []string{"dpkg-deb", "dpkg-shlibdeps"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	const (
		daemon = "packaging/deb/prepare-package.sh"
		report = "packaging/report/deb/prepare-package.sh"
	)
	tests := []struct {
		name, script string
		change       func(*testing.T, debFixture)
		want         string // Empty: the package is accepted.
	}{
		{name: "resman", script: daemon},
		{name: "report", script: report},
		{name: "resman with a report file", script: daemon, want: "contains the report", change: func(t *testing.T, f debFixture) {
			if err := os.WriteFile(filepath.Join(f.dir, "usr/bin/resman-report"), nil, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "resman with libpam", script: daemon, want: "depends on PAM", change: func(t *testing.T, f debFixture) {
			f.replace(t, "DEBIAN/control", "Depends: ", "Depends: libpam0g (>= 1.1), ")
		}},
		{name: "report for a range of versions", script: report, want: "identical resman version", change: func(t *testing.T, f debFixture) {
			f.replace(t, "DEBIAN/control", "resman (= ", "resman (>= ")
		}},
		{name: "report for another release", script: report, want: "identical resman version", change: func(t *testing.T, f debFixture) {
			f.replace(t, "DEBIAN/control", "resman (= 9.9.9-7)", "resman (= 9.9.9-6)")
		}},
		{name: "report without its guide", script: report, want: "/usr/share/doc/resman-report/NODE-REPORT.md -rw-r--r--", change: func(t *testing.T, f debFixture) {
			if err := os.Remove(filepath.Join(f.dir, "usr/share/doc/resman-report/NODE-REPORT.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "readable TLS directory", script: report, want: "/etc/resman-report/tls drwxr-x---", change: func(t *testing.T, f debFixture) {
			if err := os.Chmod(filepath.Join(f.dir, "etc/resman-report/tls"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "TLS directory without its group", script: report, want: "does not give /etc/resman-report/tls to the resman-report group",
			change: func(t *testing.T, f debFixture) {
				f.replace(t, "DEBIAN/postinst", "chown root:resman-report", "chown root:root")
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newDebFixture(t, tt.script)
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

func TestReportRPMSubpackage(t *testing.T) {
	spec, _, _ := strings.Cut(readTextFile(t, filepath.Join(repositoryRoot(t), "packaging/rpm/resman.spec")), "%changelog")
	_, declaration, found := strings.Cut(spec, "%package -n resman-report\n")
	if !found {
		t.Fatal("the spec has no resman-report package")
	}
	declaration, _, _ = strings.Cut(declaration, "%description")
	// The program contains MIT, BSD, Apache and 0BSD files; see collect-notices.sh.
	if !strings.Contains(declaration, "\nLicense: GPLv3 and MIT and BSD and ASL 2.0 and 0BSD\n") {
		t.Error("the License tag does not name every licence in the program")
	}
	if !strings.Contains(declaration, "Requires: %{name} = %{version}-%{release}\n") {
		t.Error("resman-report does not require the identical version and release of resman")
	}
	_, files, found := strings.Cut(spec, "%files -n resman-report\n")
	if !found {
		t.Fatal("resman-report has no file list")
	}
	for _, want := range []string{
		"%dir %attr(0750,root,resman-report) %{_sysconfdir}/resman-report/tls",
		"%config(noreplace) %{_sysconfdir}/pam.d/resman-report\n",
		"%config(noreplace) %{_sysconfdir}/pam.d/resman-report-recheck\n",
		"%dir %{_docdir}/resman-report\n",
		"%doc %{_docdir}/resman-report/NODE-REPORT.md\n",
	} {
		if !strings.Contains(files, want) {
			t.Errorf("the file list lacks %q", want)
		}
	}
	_, daemonFiles, _ := strings.Cut(spec, "%files\n")
	daemonFiles, _, _ = strings.Cut(daemonFiles, "%files -n")
	if strings.Contains(daemonFiles, "report") {
		t.Error("the resman package lists a file of the report")
	}
}

// apt removes resman-report when it gets a new resman alone, because the report requires
// the identical version.
func TestDebInstallKeepsAnInstalledReport(t *testing.T) {
	root := repositoryRoot(t)
	for _, tt := range []struct {
		name, state string
		report      bool
	}{
		{name: "installed", state: "echo installed", report: true},
		{name: "removed but not purged", state: "echo config-files"},
		{name: "never installed", state: "exit 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			for name, body := range map[string]string{"dpkg-query": tt.state, "sudo": `echo "run: $*"`} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			// --old-file: the packages are not built again.
			cmd := exec.Command("make", "--no-print-directory", "--old-file=deb", "deb-install", "DEB_ARCH=amd64", "DEB_BUILD_DIR=/packages")
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("make deb-install: %v\n%s", err, output)
			}
			if !strings.Contains(string(output), "run: apt-get install -y /packages/resman_") {
				t.Fatalf("resman is not installed:\n%s", output)
			}
			if got := strings.Contains(string(output), " /packages/resman-report_"); got != tt.report {
				t.Errorf("installs the report = %v, want %v:\n%s", got, tt.report, output)
			}
		})
	}
}

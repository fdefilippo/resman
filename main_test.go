package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/app"
	"github.com/fdefilippo/resman/internal/systemdunit"
)

func TestApplicationExitCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "transient runtime failure", err: errors.New("listener temporarily unavailable"), want: exitStatusFailure},
		{name: "configuration or capability rejection", err: app.NewPermanentStartupError(errors.New("operator action required")), want: exitStatusConfiguration},
		{name: "systemd adapter connection failure is retried", err: fmt.Errorf("initialize systemd-native enforcement: %w",
			&systemdunit.AdapterError{Reason: systemdunit.ReasonBusUnavailable, Operation: "construct"}), want: exitStatusFailure},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := applicationExitCode(tt.err); got != tt.want {
				t.Fatalf("applicationExitCode() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestInvalidConfigurationExitsWithPermanentStartupStatus(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		required []string
	}{
		{name: "invalid threshold", content: "CPU_THRESHOLD=0\n"},
		{
			name:    "comma-bearing regex quantifier",
			content: "USER_INCLUDE_LIST=^svc[0-9]{2,4}$\n",
			required: []string{
				"USER_INCLUDE_LIST", "^svc[0-9]{2,4}$", "comma is the list separator", "expanding the alternatives",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "invalid.conf")
			if err := os.WriteFile(configPath, []byte(tt.content), 0600); err != nil {
				t.Fatalf("write invalid configuration: %v", err)
			}

			cmd := exec.Command(os.Args[0], "-test.run=TestMainInvalidConfigurationHelper")
			cmd.Env = append(os.Environ(),
				"RESMAN_MAIN_HELPER=invalid-configuration",
				"RESMAN_MAIN_HELPER_CONFIG="+configPath,
			)
			output, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("main subprocess error = %v, want exit status %d; output=%s", err, exitStatusConfiguration, output)
			}
			if got := exitErr.ExitCode(); got != exitStatusConfiguration {
				t.Fatalf("main subprocess exit status = %d, want %d; output=%s", got, exitStatusConfiguration, output)
			}
			if !strings.Contains(string(output), "Failed to load configuration") {
				t.Fatalf("main subprocess output lacks configuration diagnostic: %s", output)
			}
			for _, required := range tt.required {
				if !strings.Contains(string(output), required) {
					t.Errorf("main subprocess output %q omits %q", output, required)
				}
			}
		})
	}
}

func TestMainInvalidConfigurationHelper(t *testing.T) {
	if os.Getenv("RESMAN_MAIN_HELPER") != "invalid-configuration" {
		return
	}

	flag.CommandLine = flag.NewFlagSet("resman", flag.ContinueOnError)
	os.Args = []string{"resman", "--config", os.Getenv("RESMAN_MAIN_HELPER_CONFIG")}
	main()
	t.Fatal("main returned after invalid configuration")
}

func TestCheckCommandUsesBothFlagFormsAndNeverStartsDaemon(t *testing.T) {
	for _, tt := range []struct {
		name    string
		equals  bool
		missing bool
		invalid bool
	}{
		{name: "double dash"}, {name: "equals form", equals: true}, {name: "missing file", missing: true}, {name: "invalid config", invalid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "resman.conf")
			points := filepath.Join(dir, "cpu.map")
			if err := os.WriteFile(points, []byte("[resman-cpu-points-map-v1]\n"), 0600); err != nil {
				t.Fatal(err)
			}
			content := "ENFORCEMENT_MODE=observation_only\nCPU_POINTS_FILE=" + points + "\nUSER_INCLUDE_LIST=.*\nLOG_FILE=" + filepath.Join(dir, "never.log") + "\nMETRICS_DB_ENABLED=true\nMETRICS_DB_PATH=" + filepath.Join(dir, "never-db", "metrics.db") + "\n"
			if tt.invalid {
				content += "CPU_THRESHOLD=0\n"
			}
			if !tt.missing {
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainCheckHelper$")
			form := "separate"
			if tt.equals {
				form = "equals"
			}
			cmd.Env = append(os.Environ(), "RESMAN_CHECK_HELPER="+path, "RESMAN_CHECK_FORM="+form)
			output, err := cmd.CombinedOutput()
			want := 0
			if tt.invalid || tt.missing {
				want = 78
			}
			code := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("check failed: %v %s", err, output)
				}
				code = exitErr.ExitCode()
			}
			if code != want {
				t.Fatalf("exit=%d want=%d output=%s", code, want, output)
			}
			for _, name := range []string{"never.log", "never-db"} {
				if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Fatalf("check changed runtime artifact %s: %v", name, err)
				}
			}
			if want == 0 && !strings.Contains(string(output), "unverified runtime_permissions") {
				t.Fatalf("missing operational limitation: %s", output)
			}
		})
	}
}

func TestMainCheckHelper(t *testing.T) {
	path := os.Getenv("RESMAN_CHECK_HELPER")
	if path == "" {
		return
	}
	flag.CommandLine = flag.NewFlagSet("resman", flag.ExitOnError)
	os.Args = []string{"resman", "--check", "--config", path}
	if os.Getenv("RESMAN_CHECK_FORM") == "equals" {
		os.Args = []string{"resman", "-config=" + path, "-check=true"}
	}
	main()
}

// TestDaemonDoesNotLinkPAM keeps the dependencies of the separately packaged
// report out of the daemon binary (Rule 22), however indirect the import.
func TestDaemonDoesNotLinkPAM(t *testing.T) {
	dependencies := func(target string) string {
		t.Helper()
		command := exec.Command("go", "list", "-deps", target)
		var stderr strings.Builder
		command.Stderr = &stderr
		output, err := command.Output()
		if err != nil {
			t.Fatalf("go list -deps %s: %v\n%s", target, err, &stderr)
		}
		return string(output)
	}
	const pamModule, chartModule = "github.com/msteinert/pam/v2", "github.com/go-echarts/go-echarts/v2"
	daemon := dependencies(".")
	for _, module := range []string{pamModule, chartModule} {
		if strings.Contains(daemon, module) {
			t.Errorf("the daemon depends on %s", module)
		}
	}
	// Proves that the listing would show the module.
	if !strings.Contains(dependencies("./cmd/resman-report"), pamModule) {
		t.Errorf("resman-report does not depend on %s", pamModule)
	}
}

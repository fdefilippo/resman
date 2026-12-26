package layout

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradeGuideCoversBreakingContracts(t *testing.T) {
	root := repositoryRoot(t)
	guide := readTextFile(t, filepath.Join(root, "docs/UPGRADING.md"))

	required := []string{
		"# Upgrading from ResMan 1.25.x through 1.43.0 to ResMan 1.43.1",
		"/etc/" + "resman.conf.rpmsave",
		"/etc/" + "resman.conf.backup_*",
		"/var/lib/resman/metrics.db",
		"schema version is 7",
		"CPU_QUOTA_LIMITED",
		"PROMETHEUS_METRICS_BIND_HOST",
		"METRICS_CACHE_TTL",
		"revision `2026-07-28`",
		"`MCP_TLS_CA_FILE`",
		"`/health`",
		"`set_user_include_list`",
		"`observed_users_cpu_usage`",
		"`cpu_max_available`",
		"`permission_denied`",
		"constant `hostname`",
		"`resman_cpu_eligible_users_*`",
		"ResManCPULimitsNotActivating",
		"resman_procfs_unavailable_processes",
		"RESMAN_LIMIT_ENFORCEABLE_CPU_USAGE_PERCENT",
		"`observation_only`",
		"`PROCESS_EXCLUDE_LIST`",
		"`POLLING_INTERVAL`",
		"`IO_READ_BPS`",
		"`IO_READ_IOPS`",
		"continuous eligible-user churn",
		"`MIN_ACTIVE_TIME`",
		"`memory.max`",
		"status 78",
		"no restoration-only path",
		"rootful Podman",
	}
	for _, text := range required {
		if !strings.Contains(guide, text) {
			t.Errorf("upgrade guide is missing contract %q", text)
		}
	}

	visible := strings.Count(guide, "**Visible change.**")
	causes := strings.Count(guide, "**Cause.**")
	actions := strings.Count(guide, "**Action.**")
	if visible < 20 {
		t.Errorf("upgrade guide has only %d structured discontinuities, want at least 20", visible)
	}
	if visible != causes || visible != actions {
		t.Errorf("upgrade guide structure differs: visible=%d causes=%d actions=%d", visible, causes, actions)
	}
	if strings.Contains(guide, "resman-4pw") {
		t.Error("operator upgrade guide must describe contracts, not tracker issue numbers")
	}
}

// The operator of the node report must find what the packages and the program use.
func TestNodeReportGuideCoversItsContracts(t *testing.T) {
	root := repositoryRoot(t)
	for path, required := range map[string][]string{
		"docs/NODE-REPORT.md": {
			"`REPORT_ALLOWED_GROUPS`",
			"`REPORT_BIND_HOST`",
			"`REPORT_BIND_PORT`",
			"`REPORT_TLS_CERT_FILE`",
			"`REPORT_TLS_KEY_FILE`",
			"`resman-report`",
			"`resman-report-recheck`",
			"`resman-report.service`",
			"`resman-report-auth.socket`",
			"`resman-report-auth@.service`",
			"status 75",
			"status 78",
			"ResMan stores no I/O history",
			"`Session check unavailable`",
			"`operation=recheck`",
			"empty `REPORT_ALLOWED_GROUPS=`",
		},
		"docs/resman-report.8": {"/usr/share/doc/resman-report/NODE-REPORT.md", "members can read the private key"},
		"docs/UPGRADING.md":    {"Nothing changes until `REPORT_ALLOWED_GROUPS` names a group", "NODE-REPORT.md", "`man resman-report`"},
		"README.md":            {"docs/NODE-REPORT.md"},
	} {
		// A phrase may continue on the next line.
		content := strings.Join(strings.Fields(readTextFile(t, filepath.Join(root, path))), " ")
		for _, text := range required {
			if !strings.Contains(content, text) {
				t.Errorf("%s is missing %q", path, text)
			}
		}
	}
}

func TestUpgradeGuideIsReferencedAndPackaged(t *testing.T) {
	root := repositoryRoot(t)
	tests := []struct {
		path     string
		required []string
	}{
		{
			path:     "README.md",
			required: []string{"docs/UPGRADING.md"},
		},
		{
			path:     "docs/resman.8",
			required: []string{"/usr/share/doc/resman/UPGRADING.md", "Upgrade from 1.25.x through 1.43.0 to 1.43.1"},
		},
		{
			path:     "packaging/deb/control.in",
			required: []string{"Read /usr/share/doc/resman/UPGRADING.md before upgrading from 1.25.x through 1.43.0 to 1.43.1"},
		},
		{
			path:     "packaging/rpm/resman.spec",
			required: []string{"Read /usr/share/doc/resman/UPGRADING.md before upgrading from 1.25.x through 1.43.0 to 1.43.1"},
		},
		{
			path: "packaging/deb/prepare-package.sh",
			required: []string{
				`install -m 0644 "$project_dir/docs/UPGRADING.md"`,
				`"$package_dir/usr/share/doc/resman/UPGRADING.md"`,
			},
		},
		{
			path: "packaging/layout/verify-package-layout.sh",
			required: []string{
				`assert_entry '/usr/share/doc/resman/UPGRADING.md' '-rw-r--r--' 'root/root'`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			content := readTextFile(t, filepath.Join(root, tt.path))
			for _, required := range tt.required {
				if !strings.Contains(content, required) {
					t.Errorf("%s is missing upgrade reference %q", tt.path, required)
				}
			}
		})
	}
}

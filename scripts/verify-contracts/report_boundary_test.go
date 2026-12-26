package main

import (
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

func TestReportBoundary(t *testing.T) {
	const module = "github.com/fdefilippo/resman/"
	tests := []struct {
		name     string
		path     string
		imports  []string
		findings int
	}{
		{"PAM in daemon", "internal/app/x.go", []string{"github.com/msteinert/pam/v2"}, 1},
		{"HTML template in metrics", "metrics/x.go", []string{"html/template"}, 1},
		{"go-echarts in daemon", "metrics/x.go", []string{"github.com/go-echarts/go-echarts/v2/charts"}, 1},
		{"report web in state", "state/x.go", []string{module + "internal/nodereport/web"}, 1},
		{"report root package in state", "state/x.go", []string{module + "internal/nodereport"}, 1},
		{"report command subpackage in daemon", "internal/app/x.go", []string{module + "cmd/resman-report/assets"}, 1},
		{"report command subpackage in main", "main.go", []string{module + "cmd/resman-report/assets"}, 1},
		{"report command is not a prefix", "cmd/resman-reporter/main.go", []string{"html/template"}, 1},
		{"report tree is not a prefix", "internal/nodereportx/x.go", []string{"html/template"}, 1},
		{"database in report web", "internal/nodereport/web/x.go", []string{module + "database"}, 1},
		{"config in report command", "cmd/resman-report/main.go", []string{module + "config"}, 1},
		{"module root in report command", "cmd/resman-report/main.go", []string{strings.TrimSuffix(module, "/")}, 1},
		{"below an allowed leaf package", "cmd/resman-report/main.go", []string{module + "internal/tlsconfig/extra"}, 1},
		{"each forbidden import is reported", "cmd/resman-report/main.go", []string{module + "config", module + "state"}, 2},
		{"enforcement code in report API", "internal/reportapi/x.go", []string{module + "state"}, 1},
		{"allowed leaf in report API", "internal/reportapi/x.go", []string{module + "internal/tlsconfig"}, 1},
		{"report tree in report API", "internal/reportapi/x.go", []string{module + "internal/nodereport"}, 1},
		{"standard library in report API", "internal/reportapi/x.go", []string{"encoding/json", "time"}, 0},
		{"enforcement code in TLS settings", "internal/tlsconfig/x.go", []string{module + "config"}, 1},
		{"report API in HTTP security", "internal/httpsecurity/x.go", []string{module + "internal/reportapi"}, 1},
		{"another leaf in service notification", "internal/sdnotify/x.go", []string{module + "internal/httpsecurity"}, 1},
		{"logging below a leaf package", "internal/sdnotify/extra/x.go", []string{module + "logging"}, 1},
		{"leaf name is not a prefix", "internal/sdnotifyx/x.go", []string{module + "logging"}, 0},
		{"standard library in service notification", "internal/sdnotify/x.go", []string{"net", "os"}, 0},
		{"service notification in daemon", "internal/app/x.go", []string{module + "internal/sdnotify"}, 0},
		{"HTML and report API in report web", "internal/nodereport/web/x.go", []string{"html/template", module + "internal/reportapi"}, 0},
		{"every allowed import in report command", "cmd/resman-report/main.go", []string{
			"github.com/msteinert/pam/v2",
			"github.com/go-echarts/go-echarts/v2/charts",
			module + "internal/reportapi",
			module + "internal/nodereport",
			module + "internal/nodereport/web",
			module + "internal/tlsconfig",
			module + "internal/httpsecurity",
			module + "internal/sdnotify",
		}, 0},
		{"database in report socket", "internal/reportsocket/x.go", []string{module + "database"}, 0},
		{"test file in daemon", "state/x_test.go", []string{"html/template", module + "internal/nodereport/web"}, 0},
		{"test file in report tree", "internal/nodereport/web/x_test.go", []string{module + "database"}, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content := "package fixture\n"
			for _, imported := range test.imports {
				content += "import _ " + strconv.Quote(imported) + "\n"
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, test.path, content, 0)
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			result := checkReportBoundary([]goSource{{
				path: test.path,
				file: file,
				fset: fset,
				test: strings.HasSuffix(test.path, "_test.go"),
			}})
			if result.name != "report-boundary" {
				t.Fatalf("check name = %q, want report-boundary", result.name)
			}
			if len(result.findings) != test.findings {
				t.Fatalf("findings = %d, want %d: %+v", len(result.findings), test.findings, result.findings)
			}
			for _, item := range result.findings {
				if item.path != test.path || item.line < 2 {
					t.Fatalf("finding does not identify the import: %+v", item)
				}
			}
		})
	}
}

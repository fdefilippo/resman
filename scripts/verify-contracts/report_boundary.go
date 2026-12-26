package main

import (
	"path"
	"strconv"
	"strings"
)

const modulePath = "github.com/fdefilippo/resman"

// checkReportBoundary keeps the optional read-only report (Rule 22) out of
// the daemon and keeps enforcement code out of the report.
func checkReportBoundary(sources []goSource) checkResult {
	result := checkResult{name: "report-boundary"}
	for _, source := range productionGoFiles(sources) {
		dir := path.Dir(source.path)
		reportTree := withinTree(dir, "cmd/resman-report") || withinTree(dir, "internal/nodereport")
		reportAPI := withinTree(dir, "internal/reportapi")
		for _, spec := range source.file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				result.fail(source.path, sourceLine(source, spec.Pos()), "unreadable import path %s", spec.Path.Value)
				continue
			}
			local, inModule := moduleImport(imported)
			switch {
			case reportAPI && inModule:
				result.fail(source.path, sourceLine(source, spec.Pos()),
					"internal/reportapi imports %q; it must not import another package of this module", imported)
			case reportTree && inModule && !reportMayImport(local):
				result.fail(source.path, sourceLine(source, spec.Pos()),
					"report code imports %q, which is not an allowed module package", imported)
			case !reportTree && reportOnlyImport(imported):
				result.fail(source.path, sourceLine(source, spec.Pos()),
					"%q is allowed only below cmd/resman-report and internal/nodereport", imported)
			}
		}
	}
	return result
}

func withinTree(dir, tree string) bool {
	return dir == tree || strings.HasPrefix(dir, tree+"/")
}

// moduleImport returns the path of an import relative to this module's root.
func moduleImport(imported string) (string, bool) {
	if imported == modulePath {
		return ".", true
	}
	return strings.CutPrefix(imported, modulePath+"/")
}

func reportMayImport(local string) bool {
	switch local {
	case "internal/reportapi", "internal/tlsconfig", "internal/httpsecurity", "internal/sdnotify":
		return true
	}
	return withinTree(local, "internal/nodereport")
}

// reportOnlyImport reports whether an import brings in a dependency reserved
// to the separately packaged report.
func reportOnlyImport(imported string) bool {
	if local, inModule := moduleImport(imported); inModule {
		return withinTree(local, "cmd/resman-report") || withinTree(local, "internal/nodereport")
	}
	return imported == "html/template" ||
		withinTree(imported, "github.com/msteinert/pam") ||
		withinTree(imported, "github.com/go-echarts")
}

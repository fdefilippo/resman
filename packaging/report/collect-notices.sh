#!/bin/sh
# Collect the licences of everything that others wrote and resman-report contains: the
# embedded browser files, the Go modules linked into the program and the Go library.
# It asks the Go command for the modules, so the list cannot miss a new one.
set -eu

if [ "$#" -ne 1 ]; then
    echo "usage: $0 OUTPUT_DIR" >&2
    exit 2
fi
mkdir -p "$1"
output=$(CDPATH='' cd -- "$1" && pwd)
go_bin=${GO:-go}

cd -- "$(dirname -- "$0")/../.."
assets=internal/nodereport/web/assets
install -d -m 0755 "$output/assets/licenses" "$output/go-modules"
install -m 0644 "$assets/THIRD-PARTY.md" "$output/assets/"
install -m 0644 "$assets"/licenses/*.txt "$output/assets/licenses/"

# collect NAME DIR copies the licence and notice files of one module.
collect() {
    found=false
    for file in "$2"/LICENSE* "$2"/LICENCE* "$2"/COPYING* "$2"/NOTICE*; do
        [ -f "$file" ] || continue
        install -D -m 0644 "$file" "$output/go-modules/$1/$(basename -- "$file")"
        found=true
    done
    if [ "$found" = false ]; then
        echo "no licence file for $1 in $2" >&2
        exit 1
    fi
}

modules=$(CGO_ENABLED=1 "$go_bin" list -deps \
    -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/resman-report | sort -u)
if [ -z "$modules" ]; then
    echo "the Go command names no module of resman-report" >&2
    exit 1
fi
while read -r name dir; do
    collect "$name" "$dir"
done <<LIST
$modules
LIST
collect "$("$go_bin" env GOVERSION)" "$("$go_bin" env GOROOT)"

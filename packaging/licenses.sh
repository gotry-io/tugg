#!/bin/sh
# Prints the licenses of everything the program holds: Go and the modules it is built from.
set -eu
cd "$(dirname "$0")/.."

go mod download # go list names no directory for a module that is not here

show() {
    printf '\n%s\n----------------------------------------\n\n' "$1"
    cat "$2"
    echo
}

# Go's own is the same text, and not every installation of Go has it.
show Go "$(go list -m -f '{{.Dir}}' golang.org/x/sys)/LICENSE"
for os in darwin linux; do
    GOOS=$os GOARCH=arm64 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/tugg ./cmd/tugg-runner ./cmd/tugg-virtual
done | sort -u | while read -r module directory; do
    found=
    for file in "$directory"/LICENSE* "$directory"/LICENCE* "$directory"/COPYING* "$directory"/NOTICE*; do
        [ -f "$file" ] || continue
        show "$module" "$file"
        found=yes
    done
    [ "$found" ] || { echo "$module has no license file" >&2; exit 1; }
done

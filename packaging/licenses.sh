#!/bin/sh
# Prints the licenses of everything the program holds: Go and the modules it is built from.
set -eu
cd "$(dirname "$0")/.."

show() {
    printf '\n%s\n----------------------------------------\n\n' "$1"
    cat "$2"
    echo
}

go=$(go env GOROOT)
[ -f "$go/LICENSE" ] || go=${go%/*} # where Homebrew has it
show Go "$go/LICENSE"
for os in darwin linux; do
    GOOS=$os go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/tugg
done | sort -u | while read -r module directory; do
    found=
    for file in "$directory"/LICENSE* "$directory"/LICENCE* "$directory"/COPYING* "$directory"/NOTICE*; do
        [ -f "$file" ] || continue
        show "$module" "$file"
        found=yes
    done
    [ "$found" ] || { echo "$module has no license file" >&2; exit 1; }
done

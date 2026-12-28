#!/bin/sh
# Installs tugg on macOS and Linux, or replaces it with this version:
#
#   curl -fsSL @BASE@/install.sh | sh
#
# It downloads tugg for this system, checks it against the SHA-256 below, and puts it into
# ~/.local/bin. Then it runs `tugg setup`, which shows what it places and asks first. Nothing needs
# root, and `tugg uninstall` removes everything.
set -eu

VERSION="@VERSION@"
BASE="@BASE@"

fail() {
    printf 'tugg install: %s\n' "$*" >&2
    exit 1
}

case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) fail "tugg runs on macOS and Linux, not on $(uname -s)" ;;
esac
case "$(uname -m)" in
    arm64 | aarch64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
    *) fail "tugg is built for arm64 and amd64, not for $(uname -m)" ;;
esac
case "$os-$arch" in
    darwin-arm64) sum="@SHA256_DARWIN_ARM64@" ;;
    darwin-amd64) sum="@SHA256_DARWIN_AMD64@" ;;
    linux-arm64) sum="@SHA256_LINUX_ARM64@" ;;
    linux-amd64) sum="@SHA256_LINUX_AMD64@" ;;
esac
[ -n "$sum" ] || fail "this version was not built for $os on $arch"

for tool in curl tar mktemp; do
    command -v "$tool" >/dev/null 2>&1 || fail "$tool is needed to install tugg"
done
if command -v sha256sum >/dev/null 2>&1; then
    digest() { sha256sum "$1" | cut -d ' ' -f 1; }
elif command -v shasum >/dev/null 2>&1; then
    digest() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
else
    fail "sha256sum or shasum is needed to check the download"
fi

to="$HOME/.local/bin"
mkdir -p "$to"
# In the same directory, so that the new program takes the place of a running one in one step.
new=$(mktemp -d "$to/.tugg-install.XXXXXX")
trap 'rm -rf "$new"' EXIT
file="tugg-$VERSION-$os-$arch.tar.gz"
printf 'Downloading tugg %s for %s on %s.\n' "$VERSION" "$os" "$arch"
curl -fsSL --proto "=${BASE%%:*}" -o "$new/$file" "$BASE/$file" || fail "downloading $BASE/$file failed"
[ "$(digest "$new/$file")" = "$sum" ] ||
    fail "$file does not match the checksum in this script; nothing was installed"
tar -xzf "$new/$file" -C "$new" tugg || fail "unpacking $file failed"
mv -f "$new/tugg" "$to/tugg"
printf 'Installed tugg %s to %s.\n' "$VERSION" "$to/tugg"

case ":$PATH:" in
    *":$to:"*) ;;
    *) printf '%s is not in your PATH. Add it in the settings of your shell.\n' "$to" ;;
esac
if [ -n "${TUGG_NO_SETUP:-}" ]; then # tugg upgrade does the rest
    :
elif (: </dev/tty) 2>/dev/null; then
    "$to/tugg" setup </dev/tty
else
    printf 'Next: %s setup --yes, which starts the coordinator when you log in\n' "$to/tugg"
fi

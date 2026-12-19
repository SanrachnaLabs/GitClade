#!/bin/sh
# Install clade, the GitClade command-line tool.
#
#   curl -fsSL https://github.com/SanrachnaLabs/GitClade/releases/latest/download/install.sh | sh
#
# Environment:
#   CLADE_VERSION       release tag to install, e.g. v0.1.0 (default: latest)
#   CLADE_INSTALL_DIR   folder to install into (default: /usr/local/bin if
#                       writable, else ~/.local/bin)
#
# Supports Linux and macOS on amd64 and arm64. Needs curl or wget, tar, and
# sha256sum or shasum. clade itself needs git 2.45 or newer at run time.

set -eu

REPO="SanrachnaLabs/GitClade"
MIN_GIT_MAJOR=2
MIN_GIT_MINOR=45

say() { printf '%s\n' "$*"; }
fail() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

detect_platform() {
	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) fail "unsupported OS $(uname -s): clade runs on Linux and macOS (on Windows, use WSL2)" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "unsupported CPU $(uname -m): clade is built for amd64 and arm64" ;;
	esac
}

download() { # url file
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 3 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		fail "curl or wget is required"
	fi
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		fail "sha256sum or shasum is required to verify the download"
	fi
}

pick_install_dir() {
	if [ -n "${CLADE_INSTALL_DIR:-}" ]; then
		dir=$CLADE_INSTALL_DIR
	elif [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
		dir=/usr/local/bin
	else
		dir="$HOME/.local/bin"
	fi
	mkdir -p "$dir" || fail "cannot create $dir"
	[ -w "$dir" ] || fail "$dir is not writable; set CLADE_INSTALL_DIR to a folder you own, or rerun with: curl -fsSL <this script's URL> | sudo sh"
}

check_git() {
	if ! command -v git >/dev/null 2>&1; then
		say "warning: git is not installed; clade needs git $MIN_GIT_MAJOR.$MIN_GIT_MINOR or newer"
		return
	fi
	git_version=$(git --version | sed -n 's/^git version \([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1 \2/p')
	# shellcheck disable=SC2086 # split "2 45" into $1 and $2
	set -- $git_version
	if [ $# -ne 2 ]; then
		say "warning: could not read the git version; clade needs git $MIN_GIT_MAJOR.$MIN_GIT_MINOR or newer"
	elif [ "$1" -lt "$MIN_GIT_MAJOR" ] || { [ "$1" -eq "$MIN_GIT_MAJOR" ] && [ "$2" -lt "$MIN_GIT_MINOR" ]; }; then
		say "warning: git $1.$2 is too old; clade needs git $MIN_GIT_MAJOR.$MIN_GIT_MINOR or newer"
	fi
}

main() {
	detect_platform
	archive="clade_${os}_${arch}.tar.gz"
	version=${CLADE_VERSION:-latest}
	if [ "$version" = latest ]; then
		base="https://github.com/$REPO/releases/latest/download"
	else
		case "$version" in v*) ;; *) version="v$version" ;; esac
		base="https://github.com/$REPO/releases/download/$version"
	fi
	# For testing against local files; not part of the documented interface.
	base=${CLADE_DOWNLOAD_BASE:-$base}

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT INT TERM

	say "Downloading $archive ($version)..."
	download "$base/$archive" "$tmp/$archive" || fail "download failed: $base/$archive"
	download "$base/checksums.txt" "$tmp/checksums.txt" || fail "download failed: $base/checksums.txt"

	expected=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
	[ -n "$expected" ] || fail "$archive is not listed in checksums.txt"
	actual=$(sha256 "$tmp/$archive")
	[ "$expected" = "$actual" ] || fail "checksum mismatch for $archive (expected $expected, got $actual)"

	tar -xzf "$tmp/$archive" -C "$tmp" clade git-remote-clade || fail "could not unpack $archive"

	pick_install_dir
	install -m 0755 "$tmp/clade" "$dir/clade" || fail "could not install to $dir"
	# git finds clade:: remotes (clade clone) through git-remote-clade, which is
	# clade itself started under that name: link it, or copy it where links fail.
	rm -f "$dir/git-remote-clade"
	ln -s clade "$dir/git-remote-clade" 2>/dev/null ||
		install -m 0755 "$tmp/git-remote-clade" "$dir/git-remote-clade" ||
		fail "could not install git-remote-clade to $dir"
	say "Installed $("$dir/clade" version) to $dir/clade (and git-remote-clade, for clade clone)"

	case ":$PATH:" in
	*":$dir:"*) ;;
	*) say "note: $dir is not on your PATH; add it with: export PATH=\"$dir:\$PATH\"" ;;
	esac
	check_git
}

main "$@"

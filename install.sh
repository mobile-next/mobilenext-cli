#!/bin/sh
# Installs the Mobile Next command line on macOS and Linux:
#
#   curl -fsSL https://raw.githubusercontent.com/mobile-next/mobilenext-cli/main/install.sh | sh
#
# Environment:
#   MOBILENEXT_VERSION         version to install, such as 1.2.3 (default: the latest)
#   MOBILENEXT_INSTALL_DIR     where to put it (default: ~/.mobilenext/bin)
#   MOBILENEXT_NO_MODIFY_PATH  set to 1 to leave your shell profile alone
#   MOBILENEXT_RELEASES_URL    where the releases are, for tests and mirrors

set -eu

releases="${MOBILENEXT_RELEASES_URL:-https://github.com/mobile-next/mobilenext-cli/releases}"

say() { printf '%s\n' "$*" >&2; }

fail() {
	say "Error: $*"
	exit 1
}

has() { command -v "$1" >/dev/null 2>&1; }

detect_os() {
	case "$(uname -s)" in
	Darwin) echo macos ;;
	Linux) echo linux ;;
	*) fail "this script supports macOS and Linux. For Windows, download a zip from $releases" ;;
	esac
}

detect_arch() {
	# A shell under Rosetta says x86_64 on an Apple silicon Mac.
	if [ "$(uname -s)" = Darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
		echo arm64
		return
	fi
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	arm64 | aarch64) echo arm64 ;;
	*) fail "there is no build for $(uname -m)" ;;
	esac
}

# The latest release is where this address redirects to. Unlike the API, it has no rate limit.
latest_version() {
	url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$releases/latest") ||
		fail "could not reach $releases"
	echo "${url##*/}"
}

sha256() {
	if has sha256sum; then
		sha256sum "$1"
	elif has shasum; then
		shasum -a 256 "$1"
	else
		fail "sha256sum or shasum is needed to check the download"
	fi | cut -d ' ' -f 1
}

extract() {
	if has unzip; then
		unzip -q "$1" -d "$2"
	elif has python3; then
		python3 -m zipfile -e "$1" "$2"
	else
		fail "unzip is needed to unpack the download; install it and run this again"
	fi
}

# Prints the profile that the user's shell reads.
shell_profile() {
	case "$(basename "${SHELL:-sh}")" in
	zsh) echo "${ZDOTDIR:-$HOME}/.zshrc" ;;
	bash) if [ -f "$HOME/.bash_profile" ]; then echo "$HOME/.bash_profile"; else echo "$HOME/.bashrc"; fi ;;
	fish) echo "${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish" ;;
	*) echo "$HOME/.profile" ;;
	esac
}

add_to_path() {
	case ":$PATH:" in
	*":$1:"*) return ;;
	esac

	profile=$(shell_profile)
	line="export PATH=\"$1:\$PATH\""
	case "$profile" in
	*.fish) line="set -gx PATH \"$1\" \$PATH" ;;
	esac

	if [ "${MOBILENEXT_NO_MODIFY_PATH:-}" != 1 ]; then
		if [ -f "$profile" ] && grep -qF "$line" "$profile"; then
			say "Open a new terminal to use it, or run:"
		elif mkdir -p "$(dirname "$profile")" 2>/dev/null && printf '\n%s\n' "$line" 2>/dev/null >>"$profile"; then
			say "Added it to your PATH in $profile. Open a new terminal, or run:"
		else
			say "Could not change $profile. Add this line to it yourself:"
		fi
	else
		say "To add it to your PATH:"
	fi
	say ""
	say "  $line"
	say ""
}

# Everything is in functions, so a download of this script that stops half way runs nothing.
main() {
	has curl || fail "curl is needed"
	os=$(detect_os)
	arch=$(detect_arch)
	version=${MOBILENEXT_VERSION:-$(latest_version)}
	version=${version#v}
	echo "$version" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+$' || fail "\"$version\" is not a version"

	dir=${MOBILENEXT_INSTALL_DIR:-$HOME/.mobilenext/bin}
	mkdir -p "$dir" || fail "could not create $dir"
	# An absolute path, as it goes into PATH.
	dir=$(cd "$dir" && pwd)

	name="mobilenext-$version-$os-$arch.zip"
	temp=$(mktemp -d)
	staged="$dir/.mobilenext-new-$$"
	trap 'rm -rf "$temp" "$staged"' EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM

	say "Downloading mobilenext $version for $os $arch..."
	curl -fsSL -o "$temp/checksums.txt" "$releases/download/v$version/checksums.txt" ||
		fail "version $version has no checksums.txt to check the download with; nothing was installed"
	curl -fsSL -o "$temp/$name" "$releases/download/v$version/$name" ||
		fail "could not download $name; nothing was installed"

	want=$(awk -v name="$name" '$2 == name { print $1 }' "$temp/checksums.txt")
	[ -n "$want" ] || fail "checksums.txt does not list $name; nothing was installed"
	[ "$(sha256 "$temp/$name")" = "$want" ] || fail "$name does not match its checksum; nothing was installed"

	extract "$temp/$name" "$temp/out"
	# Moved into place in one step, so a running copy is never half replaced.
	cp "$temp/out/mobilenext" "$staged"
	chmod 755 "$staged"
	"$staged" --version >/dev/null || fail "the download does not run on this machine; nothing was installed"
	mv -f "$staged" "$dir/mobilenext"

	say "Installed $dir/mobilenext"
	add_to_path "$dir"
	say "Next: mobilenext auth login"
}

main

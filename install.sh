#!/bin/sh
# Installs the Mobile Next command line on macOS and Linux:
#
#   curl -fsSL https://raw.githubusercontent.com/mobile-next/mobilenext-cli/main/install.sh | sh
#
# It uses Homebrew where there is one, and downloads a release everywhere else.
#
# Environment:
#   MOBILENEXT_NO_HOMEBREW     set to 1 to download a release also where there is Homebrew
#   MOBILENEXT_VERSION         version to download, such as 1.2.3 (default: the latest)
#   MOBILENEXT_INSTALL_DIR     where to put the download (default: ~/.mobilenext/bin)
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
	*) fail "this script supports macOS and Linux. On Windows, use install.ps1: see https://github.com/mobile-next/mobilenext-cli#install" ;;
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
		# -I, or it would run a zipfile.py from the current folder.
		python3 -I -m zipfile -e "$1" "$2"
	else
		fail "unzip is needed to unpack the download; install it and run this again"
	fi
}

# A terminal on macOS starts bash as a login shell, which reads the first of these that exists.
# One on Linux does not, and reads .bashrc.
bash_profile() {
	if [ "$(uname -s)" != Darwin ]; then
		echo "$HOME/.bashrc"
		return
	fi
	for name in .bash_profile .bash_login .profile; do
		if [ -f "$HOME/$name" ]; then
			echo "$HOME/$name"
			return
		fi
	done
	echo "$HOME/.bash_profile"
}

# Prints the profile that the user's shell reads.
shell_profile() {
	case "$(basename "${SHELL:-sh}")" in
	zsh) echo "${ZDOTDIR:-$HOME}/.zshrc" ;;
	bash) bash_profile ;;
	fish) echo "${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish" ;;
	*) echo "$HOME/.profile" ;;
	esac
}

add_to_path() {
	case ":$PATH:" in
	*":$1:"*)
		first=$(command -v mobilenext || true)
		[ "$first" = "$1/mobilenext" ] || say "Warning: $first comes first in your PATH, so that one runs."
		return
		;;
	esac

	# In single quotes, so that nothing in the name of the folder is run by the shell.
	profile=$(shell_profile)
	case "$profile" in
	*.fish) line="set -gx PATH '$(printf %s "$1" | sed "s/[\\\\']/\\\\&/g")' \$PATH" ;;
	*) line="export PATH='$(printf %s "$1" | sed "s/'/'\\\\''/g")':\"\$PATH\"" ;;
	esac

	if [ "${MOBILENEXT_NO_MODIFY_PATH:-}" != 1 ]; then
		if [ -f "$profile" ] && grep -qxF "$line" "$profile"; then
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

# Homebrew has only the latest version, in a folder of its own, and does not run as root. An
# earlier download stays one, or there would be two of them in PATH.
wants_homebrew() {
	[ "${MOBILENEXT_NO_HOMEBREW:-}" != 1 ] &&
		[ -z "${MOBILENEXT_VERSION:-}${MOBILENEXT_INSTALL_DIR:-}" ] &&
		[ ! -e "$HOME/.mobilenext/bin/mobilenext" ] &&
		[ "$(id -u)" != 0 ] &&
		has brew
}

# Homebrew must not read stdin, which can be the rest of this script.
install_with_homebrew() {
	say "Installing with Homebrew..."
	brew install mobile-next/tap/mobilenext </dev/null >&2
}

# Everything is in functions, so a download of this script that stops half way runs nothing.
main() {
	if wants_homebrew; then
		if install_with_homebrew; then
			say "Next: mobilenext auth login"
			return
		fi
		say "Homebrew could not install it. Downloading a release instead."
	fi

	has curl || fail "curl is needed"
	os=$(detect_os)
	arch=$(detect_arch)
	version=${MOBILENEXT_VERSION:-$(latest_version)}
	version=${version#v}
	echo "$version" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+$' || fail "\"$version\" is not a version"

	dir=${MOBILENEXT_INSTALL_DIR:-$HOME/.mobilenext/bin}
	# Checked before $(pwd), which drops a newline at the end.
	case "$dir" in
	*:* | *"
"*) fail "$dir cannot be in PATH, because of a character in its name" ;;
	esac
	mkdir -p -- "$dir" || fail "could not create $dir"
	# An absolute path, as it goes into PATH.
	dir=$(unset CDPATH && cd -- "$dir" && pwd)
	# The folders above a relative path can have one too.
	case "$dir" in
	*:* | *"
"*) fail "$dir cannot be in PATH, because of a character in its name" ;;
	esac
	[ ! -d "$dir/mobilenext" ] || fail "$dir/mobilenext is a folder; nothing was installed"

	name="mobilenext-$version-$os-$arch.zip"
	temp=$(mktemp -d)
	trap 'rm -rf "$temp"' EXIT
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
	staging=$(mktemp -d "$dir/.mobilenext.XXXXXX")
	trap 'rm -rf "$temp" "$staging"' EXIT
	cp "$temp/out/mobilenext" "$staging/mobilenext"
	chmod 755 "$staging/mobilenext"
	"$staging/mobilenext" --version >/dev/null || fail "the download does not run on this machine; nothing was installed"
	mv -f "$staging/mobilenext" "$dir/mobilenext"

	say "Installed $dir/mobilenext"
	add_to_path "$dir"
	say "Next: mobilenext auth login"
}

main

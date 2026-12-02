#!/bin/sh
# Installs rapt on Linux or macOS from GitHub Releases into ~/.local/bin. No sudo.
#
#   curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh
#
# RAPT_VERSION=v0.1.0 installs that release instead of the latest.
# RAPT_DOWNLOAD_BASE replaces https://github.com/kubilaygulacdi/rapt/releases (for tests).
# RAPT_NO_SETUP=1 leaves out 'rapt setup', which otherwise runs at the end on a terminal.
set -eu

die() {
	echo "rapt install: $*" >&2
	exit 1
}

# Everything runs from main, so a download of this script cut short runs nothing.
main() {
	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	MINGW* | MSYS* | CYGWIN*) die "on Windows, run in PowerShell: irm https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.ps1 | iex" ;;
	*) die "unsupported OS: $(uname -s) (rapt runs on Linux, macOS and Windows)" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "unsupported CPU: $(uname -m) (rapt is built for amd64 and arm64)" ;;
	esac
	# A shell running under Rosetta on Apple silicon still gets the native build.
	if [ "$os" = darwin ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null)" = 1 ]; then
		arch=arm64
	fi

	base=${RAPT_DOWNLOAD_BASE:-https://github.com/kubilaygulacdi/rapt/releases}
	if [ -n "${RAPT_VERSION:-}" ]; then
		url="$base/download/v${RAPT_VERSION#v}"
	else
		url="$base/latest/download"
	fi
	archive="rapt_${os}_${arch}.tar.gz"
	dir="$HOME/.local/bin"

	tmp=$(mktemp -d "${TMPDIR:-/tmp}/rapt-install.XXXXXX")
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM

	fetch "$url/$archive" "$tmp/$archive"
	fetch "$url/checksums.txt" "$tmp/checksums.txt"
	want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
	if command -v sha256sum >/dev/null 2>&1; then
		got=$(sha256sum "$tmp/$archive" | cut -d ' ' -f 1)
	else
		got=$(shasum -a 256 "$tmp/$archive" | cut -d ' ' -f 1)
	fi
	if [ -z "$want" ] || [ "$got" != "$want" ]; then
		die "$archive does not match checksums.txt; nothing was installed"
	fi

	tar -xzf "$tmp/$archive" -C "$tmp" rapt
	mkdir -p "$dir"
	# Copy next to the old binary, then rename over it: a running rapt keeps working.
	cp "$tmp/rapt" "$dir/.rapt.new"
	chmod 0755 "$dir/.rapt.new"
	mv -f "$dir/.rapt.new" "$dir/rapt"
	version=$("$dir/rapt" version) || die "installed $dir/rapt, but it does not run"
	echo "Installed $version to $dir/rapt"

	case ":$PATH:" in
	*":$dir:"*) ;;
	*)
		# shellcheck disable=SC2016 # $HOME and $PATH are for the user's shell to expand.
		line='export PATH="$HOME/.local/bin:$PATH"'
		echo
		echo "$dir is not on your PATH. Add it, then open a new terminal:"
		case "${SHELL:-}" in
		*/fish) echo "  fish_add_path $dir" ;;
		*/zsh) echo "  echo '$line' >> ~/.zshrc" ;;
		*/bash)
			if [ "$os" = darwin ]; then
				echo "  echo '$line' >> ~/.bash_profile"
			else
				echo "  echo '$line' >> ~/.bashrc"
			fi
			;;
		*) echo "  echo '$line' >> ~/.profile" ;;
		esac
		;;
	esac

	# rapt setup walks the rest on rapt's own screens. It reads keys from the
	# terminal, /dev/tty, so it runs under 'curl ... | sh' too, where stdin is
	# this script; with no terminal (CI, output into a file) or RAPT_NO_SETUP=1
	# it is left out.
	echo
	if [ "${RAPT_NO_SETUP:-}" != 1 ] && [ -t 1 ] && (: </dev/tty) 2>/dev/null; then
		"$dir/rapt" setup </dev/tty || true # it says itself where it stopped
	else
		echo "Next: run 'rapt setup' in a terminal."
	fi
}

fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$2" "$1" || die "download failed: $1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1" || die "download failed: $1"
	else
		die "needs curl or wget to download rapt"
	fi
}

main

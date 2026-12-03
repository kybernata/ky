#!/bin/sh
# Installs ky and kyl from the latest GitHub release of kybernata/ky, or from
# the release named by KY_VERSION. The release workflow publishes this file as
# ky-install.sh. Environment: KY_VERSION, KY_INSTALL_DIR, KY_BASE_URL.
# Everything runs inside main, called on the last line, so a truncated
# `curl | sh` download runs nothing.
set -eu

die() {
	printf '%s\n' "ky: $*" >&2
	exit 1
}

main() {
	if [ -z "${KY_INSTALL_DIR:-}" ]; then
		[ -n "${HOME:-}" ] || die 'HOME is not set; set KY_INSTALL_DIR explicitly'
		KY_INSTALL_DIR=$HOME/.local/bin
	fi
	KY_VERSION=${KY_VERSION:-}
	KY_BASE_URL=${KY_BASE_URL:-https://github.com/kybernata/ky}

	while [ "${KY_BASE_URL%/}" != "$KY_BASE_URL" ]; do
		KY_BASE_URL=${KY_BASE_URL%/}
	done
	[ -n "$KY_BASE_URL" ] || die 'KY_BASE_URL must not be empty'

	if [ -n "$KY_VERSION" ]; then
		case "$KY_VERSION" in
		*/*) die "KY_VERSION must be a release tag like v1.2.3, not a path: $KY_VERSION" ;;
		esac
		printf '%s\n' "$KY_VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' ||
			die "KY_VERSION must be a release tag like v1.2.3: $KY_VERSION"
	fi

	os=$(uname -s)
	arch=$(uname -m)
	case "$os:$arch" in
	Linux:x86_64 | Linux:amd64) platform=linux-amd64 ;;
	Darwin:arm64) platform=darwin-arm64 ;;
	MINGW*:* | MSYS*:* | CYGWIN*:* | Windows_NT:*)
		die "Windows is not supported by this installer. Supported platforms: Linux amd64 and macOS arm64. To build from source, see $KY_BASE_URL#install"
		;;
	*) die "unsupported platform: $os/$arch (supported: Linux amd64 and macOS arm64). To build from source, see $KY_BASE_URL#install" ;;
	esac
	assets="ky-$platform kyl-$platform"

	command -v curl >/dev/null 2>&1 || die 'curl is required'
	if command -v sha256sum >/dev/null 2>&1; then
		checksum_tool=sha256sum
	elif command -v shasum >/dev/null 2>&1; then
		checksum_tool=shasum
	else
		die 'sha256sum or shasum is required to verify the download'
	fi

	if [ -n "$KY_VERSION" ]; then
		download_url=$KY_BASE_URL/releases/download/$KY_VERSION
	else
		download_url=$KY_BASE_URL/releases/latest/download
	fi

	if ! tmp=$(mktemp -d "${TMPDIR:-/tmp}/ky-install.XXXXXX"); then
		die 'could not create a temporary directory'
	fi
	install_tmp_ky=
	install_tmp_kyl=
	cleanup() {
		rm -rf "$tmp"
		if [ -n "$install_tmp_ky" ]; then
			rm -f "$install_tmp_ky"
		fi
		if [ -n "$install_tmp_kyl" ]; then
			rm -f "$install_tmp_kyl"
		fi
	}
	trap cleanup 0
	trap 'exit 1' HUP INT TERM

	for asset in $assets; do
		printf 'Downloading %s...\n' "$asset"
		curl -fsSL "$download_url/$asset" -o "$tmp/$asset" || die "download failed for $asset"
	done
	curl -fsSL "$download_url/SHA256SUMS" -o "$tmp/SHA256SUMS" || die 'download failed for SHA256SUMS'

	# Both binaries are verified before anything is installed.
	for asset in $assets; do
		status=0
		checksum=$(grep "  ${asset}\$" "$tmp/SHA256SUMS") || status=$?
		[ "$status" -lt 2 ] || die "could not search SHA256SUMS (grep exit $status)"
		[ -n "$checksum" ] || die "SHA256SUMS has no entry for $asset"
		if [ "$checksum_tool" = sha256sum ]; then
			if ! printf '%s\n' "$checksum" | (cd "$tmp" && sha256sum -c -); then
				die "checksum verification failed for $asset"
			fi
		else
			if ! printf '%s\n' "$checksum" | (cd "$tmp" && shasum -a 256 -c -); then
				die "checksum verification failed for $asset"
			fi
		fi
	done

	install_dir=$KY_INSTALL_DIR
	case "$install_dir" in
	/*) ;;
	*) install_dir=./$install_dir ;;
	esac
	mkdir -p "$install_dir" || die "could not create install directory: $KY_INSTALL_DIR"
	install_dir=$(cd "$install_dir" && pwd) || die "could not enter install directory: $KY_INSTALL_DIR"
	for name in ky kyl; do
		[ ! -d "$install_dir/$name" ] || die "install destination is a directory: $install_dir/$name"
	done

	# Stage both files beside their destinations, then move them into place.
	if ! install_tmp_ky=$(mktemp "$install_dir/.ky.XXXXXX"); then
		die "could not create a temporary file in $install_dir"
	fi
	if ! install_tmp_kyl=$(mktemp "$install_dir/.kyl.XXXXXX"); then
		die "could not create a temporary file in $install_dir"
	fi
	cp "$tmp/ky-$platform" "$install_tmp_ky" || die 'could not copy the verified ky binary'
	cp "$tmp/kyl-$platform" "$install_tmp_kyl" || die 'could not copy the verified kyl binary'
	chmod 755 "$install_tmp_ky" "$install_tmp_kyl" || die 'could not make the installed binaries executable'
	mv -f "$install_tmp_ky" "$install_dir/ky" || die "could not install to $install_dir/ky"
	install_tmp_ky=
	mv -f "$install_tmp_kyl" "$install_dir/kyl" ||
		die "ky was updated in $install_dir but kyl was not; run the installer again"
	install_tmp_kyl=

	printf 'Installed ky and kyl to %s\n' "$install_dir"
	# Capture first: a pipe could SIGPIPE the binary. A failure here is not an install failure.
	version_line=$("$install_dir/ky" version 2>&1 || true)
	printf '%s\n' "$version_line" | sed -n '1p'
	case ":${PATH:-}:" in
	*":$install_dir:"*) ;;
	*) printf 'Note: %s is not on your PATH; add it to run ky and kyl.\n' "$install_dir" ;;
	esac
}

main "$@"

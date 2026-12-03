# shellcheck shell=bash
# contrib/lib/binary-flake.sh — shared steps for the generated binary-only
# flakes: contrib/promote-stable (stable, bin-vX.Y.Z) and
# contrib/publish-unstable (unstable). Source it; it defines
# functions and one table and runs nothing.
#
# Each function takes its inputs as arguments and writes only inside the
# work directory it is given, so callers share no global state.

# The binaries every build publishes (the Makefile's cross-compile target),
# keyed by the template's HASH_<KEY> placeholder. Names are written out,
# never derived.
declare -gA BF_ASSETS=(
	[KY_LINUX_AMD64]=ky-linux-amd64
	[KYL_LINUX_AMD64]=kyl-linux-amd64
	[KY_DARWIN_ARM64]=ky-darwin-arm64
	[KYL_DARWIN_ARM64]=kyl-darwin-arm64
)
# The executables each release installs, and the name each prints first on
# its identity line ("<name> <version> (commit ...)").
BF_BINARIES=(ky kyl)
BF_TEMPLATE=contrib/binary-flake.nix.in

bf_sha256_hex() {
	if command -v sha256sum >/dev/null; then
		sha256sum "$1" | awk '{ print $1 }'
	else
		shasum -a 256 "$1" | awk '{ print $1 }'
	fi
}

# bf_sri_for URL_BASE DIR ASSET — download URL_BASE/ASSET into DIR, check it
# against DIR/SHA256SUMS, and print its SRI hash.
#
# Each asset is downloaded and hashed here, not through nix: nix skips a
# download when its store already holds a path with the expected hash, so
# it would not notice an asset that no longer matches SHA256SUMS. Callers
# check every asset, not only this host's, so a wrong darwin hash cannot
# ship from a Linux machine.
bf_sri_for() {
	local url_base=$1 dir=$2 asset=$3 expected actual
	expected=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "$dir/SHA256SUMS")
	[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || {
		echo "error: SHA256SUMS has no single sha256 for ${asset}" >&2
		return 1
	}
	echo "Checking ${asset} against SHA256SUMS..." >&2
	curl -fsSL --retry 3 --retry-delay 5 --retry-all-errors -o "$dir/${asset}" "${url_base}/${asset}" || {
		echo "error: could not download ${url_base}/${asset}" >&2
		return 1
	}
	actual=$(bf_sha256_hex "$dir/${asset}")
	[[ "$actual" == "$expected" ]] || {
		echo "error: ${url_base}/${asset} has sha256 ${actual}, but SHA256SUMS says ${expected}" >&2
		return 1
	}
	nix hash convert --hash-algo sha256 --to sri "$expected"
}

# bf_asset_hashes URL_BASE DIR — download URL_BASE/SHA256SUMS into DIR, check
# every asset in BF_ASSETS, and print one HASH_<KEY>=<sri> line per asset,
# ready for bf_render.
bf_asset_hashes() {
	local url_base=$1 dir=$2 key sri
	curl -fsSL --retry 3 --retry-delay 5 --retry-all-errors -o "$dir/SHA256SUMS" "${url_base}/SHA256SUMS" || {
		echo "error: could not download ${url_base}/SHA256SUMS" >&2
		return 1
	}
	for key in "${!BF_ASSETS[@]}"; do
		sri=$(bf_sri_for "$url_base" "$dir" "${BF_ASSETS[$key]}") || return 1
		printf 'HASH_%s=%s\n' "$key" "$sri"
	done
}

# bf_nixpkgs_rev REF DIR — print the nixpkgs rev locked in REF's flake.lock,
# or nothing when REF has no readable flake.lock.
bf_nixpkgs_rev() {
	git show "$1:flake.lock" >"$2/source.lock" 2>/dev/null || return 0
	nix eval --raw --impure --expr \
		"(builtins.fromJSON (builtins.readFile $2/source.lock)).nodes.nixpkgs.locked.rev or \"\"" 2>/dev/null || true
}

# bf_render OUT NAME=VALUE... — fill BF_TEMPLATE's @NAME@ placeholders and
# write OUT. Fails when a placeholder stays unfilled. Values must not hold '|'.
bf_render() {
	local out=$1 pair
	shift
	local args=()
	for pair in "$@"; do
		args+=(-e "s|@${pair%%=*}@|${pair#*=}|g")
	done
	sed "${args[@]}" "$BF_TEMPLATE" >"$out"
	if grep -q '@[A-Z_0-9]*@' "$out"; then
		echo "error: ${BF_TEMPLATE} has a placeholder the caller did not fill" >&2
		return 1
	fi
}

# bf_build_check FLAKE_DIR VERSION_STRING — lock the flake, and on a host
# that has a published binary, build it and check that each binary prints
# "<its own name> VERSION_STRING (" as its identity line.
bf_build_check() {
	local flake=$1 want=$2 host out bin got
	(cd "$flake" && nix flake lock)
	host=$(nix eval --raw --impure --expr builtins.currentSystem)
	case "$host" in
	x86_64-linux | aarch64-darwin)
		echo "Building the binary flake for ${host}..."
		out=$(nix build --no-link --print-out-paths "path:${flake}")
		for bin in "${BF_BINARIES[@]}"; do
			# Capture first: a pipe into grep can SIGPIPE the binary (pipefail).
			got=$("$out/bin/${bin}" version) || got=""
			if ! grep -qF "${bin} ${want} (" <<<"$got"; then
				echo "error: the downloaded ${bin} does not report ${want}:" >&2
				echo "$got" >&2
				return 1
			fi
			echo "Built ${bin}: ${got%%$'\n'*}"
		done
		;;
	*) echo "note: ${host} has no published binary; skipping the build check" >&2 ;;
	esac
}

# bf_commit_tree FLAKE_DIR PARENT SUBJECT BODY — write every regular file in
# FLAKE_DIR as one tree, commit it (with PARENT as the parent when it is not
# empty), and print the commit. The working tree is never touched.
bf_commit_tree() {
	local dir=$1 parent=$2 subject=$3 body=$4 tree file
	tree=$(
		for file in "$dir"/*; do
			[[ -f "$file" ]] || continue
			printf '100644 blob %s\t%s\n' "$(git hash-object -w "$file")" "${file##*/}"
		done | git mktree
	)
	local parent_args=()
	[[ -z "$parent" ]] || parent_args=(-p "$parent")
	git commit-tree "$tree" "${parent_args[@]}" -m "$subject" -m "$body"
}

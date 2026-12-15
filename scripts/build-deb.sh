#!/usr/bin/env bash
# Build a .deb package from an already built dbc binary.
#
# usage: scripts/build-deb.sh VERSION ARCH BINARY OUTDIR [HOST_BINARY]
#
#   VERSION      package version, e.g. 1.2.0 (a leading "v" is dropped)
#   ARCH         Debian architecture: amd64, arm64, ...
#   BINARY       the dbc binary to package (built for ARCH)
#   OUTDIR       where to write dbc_VERSION_ARCH.deb
#   HOST_BINARY  a dbc binary that runs on this machine, used to generate
#                the shell completions (default: BINARY)
set -euo pipefail

if [ $# -lt 4 ]; then
	sed -n '2,12p' "$0" >&2
	exit 2
fi
version=${1#v}
arch=$2
binary=$3
outdir=$4
host_binary=${5:-$3}
root=$(cd "$(dirname "$0")/.." && pwd)

case $version in
[0-9]*) ;;
*)
	echo "version must start with a digit: $version" >&2
	exit 1
	;;
esac

pkg=$(mktemp -d)
trap 'rm -rf "$pkg"' EXIT
chmod 755 "$pkg"

install -Dm755 "$binary" "$pkg/usr/bin/dbc"
install -d "$pkg/usr/share/bash-completion/completions" \
	"$pkg/usr/share/zsh/vendor-completions" \
	"$pkg/usr/share/fish/vendor_completions.d"
"$host_binary" completion bash >"$pkg/usr/share/bash-completion/completions/dbc"
"$host_binary" completion zsh >"$pkg/usr/share/zsh/vendor-completions/_dbc"
"$host_binary" completion fish >"$pkg/usr/share/fish/vendor_completions.d/dbc.fish"
install -Dm644 "$root/README.md" "$pkg/usr/share/doc/dbc/README.md"
{
	echo "Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/"
	echo "Upstream-Name: dbc"
	echo "Source: https://github.com/nojan1/dbc"
	echo
	echo "Files: *"
	echo "Copyright: 2026 Niklas Hedlund"
	echo "License: MIT"
	sed -n '/^Permission/,$p' "$root/LICENSE" | sed 's/^$/./; s/^/ /'
} >"$pkg/usr/share/doc/dbc/copyright"
chmod 644 "$pkg/usr/share/doc/dbc/copyright"

installed_size=$(du -sk --exclude=DEBIAN "$pkg" | cut -f1)
install -d "$pkg/DEBIAN"
cat >"$pkg/DEBIAN/control" <<EOF
Package: dbc
Version: $version
Section: database
Priority: optional
Architecture: $arch
Installed-Size: $installed_size
Maintainer: Niklas Hedlund <nojan1@users.noreply.github.com>
Homepage: https://github.com/nojan1/dbc
Description: query databases through named, persistent connections
 dbc runs SQL against named SQL Server, PostgreSQL and MySQL/MariaDB
 connections. A background daemon keeps sessions open between calls and
 exits when idle. Output as tables, plain text, CSV or JSON; interactive
 mode with completion of tables and columns; saved queries.
EOF

mkdir -p "$outdir"
out="$outdir/dbc_${version}_${arch}.deb"
dpkg-deb --root-owner-group -Zxz --build "$pkg" "$out" >/dev/null
echo "$out"

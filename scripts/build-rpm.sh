#!/usr/bin/env bash
# Build an .rpm package (Fedora, RHEL, openSUSE, ...) from an already built
# dbc binary.
#
# usage: scripts/build-rpm.sh VERSION ARCH BINARY OUTDIR [HOST_BINARY]
#
#   VERSION      package version, e.g. 1.2.0 (a leading "v" is dropped and
#                "-" becomes "~", so 1.2.0-rc1 sorts before 1.2.0)
#   ARCH         Go architecture: amd64 or arm64
#   BINARY       the dbc binary to package (built for ARCH)
#   OUTDIR       where to write dbc-VERSION-1.RPMARCH.rpm
#   HOST_BINARY  a dbc binary that runs on this machine, used to generate
#                the shell completions (default: BINARY)
set -euo pipefail

if [ $# -lt 4 ]; then
	sed -n '2,14p' "$0" >&2
	exit 2
fi
version=${1#v}
version=${version//-/\~}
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

case $arch in
amd64) rpmarch=x86_64 ;;
arm64) rpmarch=aarch64 ;;
*)
	echo "unsupported architecture: $arch" >&2
	exit 1
	;;
esac

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stage=$work/stage

install -Dm755 "$binary" "$stage/usr/bin/dbc"
install -d "$stage/usr/share/bash-completion/completions" \
	"$stage/usr/share/zsh/site-functions" \
	"$stage/usr/share/fish/vendor_completions.d"
"$host_binary" completion bash >"$stage/usr/share/bash-completion/completions/dbc"
"$host_binary" completion zsh >"$stage/usr/share/zsh/site-functions/_dbc"
"$host_binary" completion fish >"$stage/usr/share/fish/vendor_completions.d/dbc.fish"
install -Dm644 "$root/README.md" "$stage/usr/share/doc/dbc/README.md"
install -Dm644 "$root/LICENSE" "$stage/usr/share/licenses/dbc/LICENSE"

cat >"$work/dbc.spec" <<EOF
# The binary is prebuilt (and possibly for another architecture than this
# machine), so skip stripping, debuginfo and dependency scanning.
%global debug_package %{nil}
%global __os_install_post %{nil}
%global _build_id_links none

Name:           dbc
Version:        $version
Release:        1
Summary:        Query databases through named, persistent connections
License:        MIT
URL:            https://github.com/nojan1/dbc
AutoReqProv:    no

%description
dbc runs SQL against named SQL Server, PostgreSQL and MySQL/MariaDB
connections. A background daemon keeps sessions open between calls and
exits when idle. Output as tables, plain text, CSV or JSON; interactive
mode with completion of tables and columns; saved queries.

%install
cp -a "$stage/." "%{buildroot}/"

%files
%attr(0755,root,root) /usr/bin/dbc
/usr/share/bash-completion/completions/dbc
/usr/share/zsh/site-functions/_dbc
/usr/share/fish/vendor_completions.d/dbc.fish
%dir /usr/share/doc/dbc
%doc /usr/share/doc/dbc/README.md
%dir /usr/share/licenses/dbc
%license /usr/share/licenses/dbc/LICENSE
EOF

rpmbuild --quiet -bb --target "$rpmarch" \
	--define "_topdir $work/rpmbuild" \
	"$work/dbc.spec" >/dev/null

mkdir -p "$outdir"
out="$outdir/dbc-${version}-1.${rpmarch}.rpm"
cp "$work/rpmbuild/RPMS/$rpmarch/dbc-${version}-1.${rpmarch}.rpm" "$out"
echo "$out"

#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "${root}/Makefile" "${work}/Makefile"
mkdir "${work}/fake" "${work}/source" "${work}/elsewhere"
cat > "${work}/fake/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == build && $2 == -o ]]
cat > "$3" <<'TOOL'
#!/usr/bin/env bash
printf '%s\0' "$@" >> "$CALLS"
TOOL
chmod +x "$3"
GO
chmod +x "${work}/fake/go"
export PATH="${work}/fake:${PATH}" CALLS="${work}/calls"
unset MAKEFLAGS MFLAGS MAKEOVERRIDES
cd "${work}"
git init -q
printf 'package sample\n' > "source/a space.go"
printf 'package sample\n' > "source/-dash.go"
mkdir -p testdata/migration
printf 'package fixture\n' > testdata/migration/frozen.go
make fmt
tr '\0' '\n' < "${CALLS}" > "${work}/arguments"
space_count=$(grep -c '^source/a space.go$' "${work}/arguments")
dash_count=$(grep -c '^source/-dash.go$' "${work}/arguments")
[[ ${space_count} == 3 && ${dash_count} == 3 ]]
if grep -Fxq 'testdata/migration/frozen.go' "${work}/arguments"; then
    echo 'fmt visited a frozen migration fixture' >&2
    exit 1
fi
ln -s "${work}/elsewhere" bin
if make build; then echo 'build accepted symlink directory' >&2; exit 1; fi
if make clean; then echo 'clean accepted symlink directory' >&2; exit 1; fi
rm bin
mkdir bin
printf sentinel > bin/unrelated
make clean
[[ $(<bin/unrelated) == sentinel ]]
unset PREFIX
if make install > "${work}/install.out" 2>&1; then
  echo 'install accepted missing PREFIX' >&2
  exit 1
fi
grep -q 'PREFIX is required' "${work}/install.out"

#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/source space" "$tmp/work"
touch "$tmp/work/.git"
cat > "$tmp/bin/git" <<'EOF'
#!/usr/bin/env bash
printf 'abc123\n'
EOF
cat > "$tmp/bin/podman" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$CAPTURE"
EOF
chmod +x "$tmp/bin/git" "$tmp/bin/podman"
export PATH="$tmp/bin:$PATH" CAPTURE="$tmp/args"
LINUX_SRC="$tmp/source space" WORKTREE="$tmp/work" OUT="$tmp/out space" \
 STOCK_KERNEL_CONFIG="$tmp/config space" "$root/scripts/build-custom-kernel.sh" --package-only
for expected in "LINUX_SRC=$tmp/source space" 'LINUX_COMMIT=abc123' \
 "WORKTREE=$tmp/work" "STOCK_KERNEL_CONFIG=$tmp/config space" \
 "OUT=$tmp/out space" "STAGE=$tmp/out space/stage" \
 "$root/scripts/build-custom-kernel.sh" --inside-container --package-only; do
    grep -Fx -- "$expected" "$CAPTURE" >/dev/null
done
[[ ! -e $tmp/work/certs/signing_key.pem && ! -e "$tmp/out space/certs/signing_key.pem" ]]

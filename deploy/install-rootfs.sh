#!/usr/bin/env bash
set -euo pipefail

# Fail closed if /data is an unmounted mountpoint.
if [ -d /data ] && command -v mountpoint >/dev/null 2>&1; then
  if ! mountpoint -q /data; then
    echo "ERROR: /data is not mounted; refusing to build or read from /data." >&2
    exit 1
  fi
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

cd "${REPO_DIR}"
if [ -n "$(git status --porcelain)" ]; then
  echo "ERROR: worktree ${REPO_DIR} has uncommitted changes; commit before deploying a release." >&2
  exit 1
fi

SHA="$(git rev-parse --short=7 HEAD)"
OPT_ROOT="${HOME}/.local/opt/webmux"
REL_DIR="${OPT_ROOT}/releases/${SHA}"
BIN_DIR="${HOME}/.local/bin"
EMPTY_DIR="${HOME}/.local/share/empty"

mkdir -p "${REL_DIR}" "${BIN_DIR}" "${EMPTY_DIR}"
make build
install -m 0755 "${REPO_DIR}/bin/webmux" "${REL_DIR}/webmux"

VERSION_OUT="$("${REL_DIR}/webmux" -version)"
echo "Staged release: ${REL_DIR}/webmux (${VERSION_OUT})"

# Atomic symlink switch for current release and ~/.local/bin/webmux
ln -sfn "${REL_DIR}" "${OPT_ROOT}/current.tmp"
mv -Tf "${OPT_ROOT}/current.tmp" "${OPT_ROOT}/current"
ln -sfn "${OPT_ROOT}/current/webmux" "${BIN_DIR}/webmux.tmp"
mv -Tf "${BIN_DIR}/webmux.tmp" "${BIN_DIR}/webmux"

# Prune older releases, retaining only current + 1 previous rollback generation.
mapfile -t RELEASES < <(ls -1dt "${OPT_ROOT}/releases/"* 2>/dev/null || true)
KEEP_COUNT=0
for dir in "${RELEASES[@]}"; do
  if [ "${dir}" = "${REL_DIR}" ]; then
    continue
  fi
  KEEP_COUNT=$((KEEP_COUNT + 1))
  if [ "${KEEP_COUNT}" -gt 1 ]; then
    echo "Pruning old release: ${dir}"
    rm -rf -- "${dir}"
  fi
done

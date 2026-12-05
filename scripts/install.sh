#!/usr/bin/env bash
# Install (or upgrade) the WeKnora-Plus CLI and bundled Agent Skills.
#
# Usage:
#   curl -fsSL https://github.com/MisonL/WeKnora-Plus/releases/latest/download/install.sh | bash
#   curl -fsSL .../install.sh | bash -s -- --upgrade
#
# Environment overrides:
#   WEKNORA_INSTALL_DIR   install directory (default $HOME/.local/bin)
#   WEKNORA_SKILLS_DIR    skills directory (default $HOME/.agents/skills)
#   WEKNORA_VERSION       exact release tag, e.g. weknora-plus-v0.9.1-r34
#   WEKNORA_RELEASES_URL  releases API override for mirrors/offline setups
#   GITHUB_TOKEN          optional; avoids anonymous GitHub API rate limits
set -euo pipefail

REPO="MisonL/WeKnora-Plus"
BINARY="weknora"
INSTALL_DIR="${WEKNORA_INSTALL_DIR:-$HOME/.local/bin}"
SKILLS_DIR="${WEKNORA_SKILLS_DIR:-$HOME/.agents/skills}"
RELEASES_URL="${WEKNORA_RELEASES_URL:-https://api.github.com/repos/${REPO}/releases}"
# Optional token; anonymous GitHub API calls are rate-limited per IP.
auth_args=()
if [ -n "${GITHUB_TOKEN:-}" ]; then
    auth_args=(-H "Authorization: Bearer ${GITHUB_TOKEN}")
fi
UPGRADE=0

for arg in "$@"; do
    case "$arg" in
        --upgrade) UPGRADE=1 ;;
        *) echo "unknown argument: $arg" >&2; exit 1 ;;
    esac
done

fail() {
    echo "install: $*" >&2
    exit 1
}

need() {
    command -v "$1" >/dev/null 2>&1 || fail "$1 is required"
}

need curl
need tar
need uname

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "${arch}" in
    x86_64|amd64) arch="amd64" ;;
    arm64|aarch64) arch="arm64" ;;
    *) fail "unsupported architecture: ${arch}" ;;
esac
case "${os}" in
    darwin|linux) ;;
    mingw*|msys*|cygwin*) fail "on Windows run scripts/install.ps1 in PowerShell instead" ;;
    *) fail "unsupported operating system: ${os}" ;;
esac

if [ -n "${WEKNORA_VERSION:-}" ]; then
    release_json="$(curl -fsSL --connect-timeout 10 --max-time 60 ${auth_args[@]+"${auth_args[@]}"} "${RELEASES_URL}/tags/${WEKNORA_VERSION}")" \
        || fail "cannot download release metadata for ${WEKNORA_VERSION}"
else
    release_json="$(curl -fsSL --connect-timeout 10 --max-time 60 ${auth_args[@]+"${auth_args[@]}"} "${RELEASES_URL}/latest")" \
        || fail "cannot download latest release metadata"
fi

tag="$(printf '%s\n' "${release_json}" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -1)"
[ -n "${tag}" ] || fail "release metadata has no tag_name"
case "${tag}" in
    weknora-plus-v*-r*) ;;
    *) fail "unexpected release tag: ${tag}" ;;
esac

asset_prefix="weknora-cli_${tag}_${os}_${arch}"
asset_name="${asset_prefix}.tar.gz"
checksum_name="${asset_prefix}.sha256"
asset_url="$(printf '%s\n' "${release_json}" | sed -n 's/.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | grep -F "/${asset_name}" | head -1)"
checksum_url="$(printf '%s\n' "${release_json}" | sed -n 's/.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | grep -F "/${checksum_name}" | head -1)"
[ -n "${asset_url}" ] && [ -n "${checksum_url}" ] || fail "release ${tag} has no ${asset_name} / ${checksum_name} assets"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT
curl -fsSL --connect-timeout 10 --max-time 300 -o "${tmp}/${asset_name}" "${asset_url}" || fail "download failed: ${asset_name}"
curl -fsSL --connect-timeout 10 --max-time 60 -o "${tmp}/${checksum_name}" "${checksum_url}" || fail "download failed: ${checksum_name}"

expected="$(awk -v name="${asset_name}" '{ f=$2; sub(/^\*/,"",f); sub(/^.*\//,"",f); if (f == name) { print $1; exit } }' "${tmp}/${checksum_name}")"
[ -n "${expected}" ] || fail "checksum file has no entry for ${asset_name}"
if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "${tmp}/${asset_name}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "${tmp}/${asset_name}" | awk '{print $1}')"
else
    fail "sha256sum or shasum is required to verify the download"
fi
[ "${actual}" = "${expected}" ] || fail "checksum mismatch for ${asset_name}"

mkdir -p "${tmp}/unpack" "${INSTALL_DIR}"
tar -xzf "${tmp}/${asset_name}" -C "${tmp}/unpack"
binary="$(find "${tmp}/unpack" -type f -name "${BINARY}" -o -type f -name "${BINARY}.exe" | head -1)"
[ -n "${binary}" ] || fail "archive has no ${BINARY} binary"
chmod +x "${binary}"
cp "${binary}" "${INSTALL_DIR}/${BINARY}"
echo "install: ${BINARY} ${tag} -> ${INSTALL_DIR}/${BINARY}"

ensure_path() {
    case ":${PATH}:" in
        *":${INSTALL_DIR}:"*) return 0 ;;
    esac

    shell_name="${SHELL:-}"
    case "${shell_name}" in
        */zsh) profile="$HOME/.zshrc" ;;
        */bash) profile="$HOME/.bashrc" ;;
        */fish)
            fish_dir="$HOME/.config/fish/conf.d"
            mkdir -p "${fish_dir}"
            profile="${fish_dir}/weknora-path.fish"
            if [ -f "${profile}" ] && grep -Fq "${INSTALL_DIR}" "${profile}"; then
                export PATH="${INSTALL_DIR}:${PATH}"
                return 0
            fi
            printf 'fish_add_path %s\n' "${INSTALL_DIR}" >> "${profile}"
            echo "install: added ${INSTALL_DIR} to PATH in ${profile}"
            export PATH="${INSTALL_DIR}:${PATH}"
            return 0
            ;;
        *) profile="$HOME/.profile" ;;
    esac

    if [ -f "${profile}" ] && grep -Fq "${INSTALL_DIR}" "${profile}"; then
        export PATH="${INSTALL_DIR}:${PATH}"
        return 0
    fi

    if printf 'export PATH="%s:$PATH"\n' "${INSTALL_DIR}" >> "${profile}" 2>/dev/null; then
        echo "install: added ${INSTALL_DIR} to PATH in ${profile}"
        export PATH="${INSTALL_DIR}:${PATH}"
    else
        echo "install: could not write ${profile}; add this line to your shell profile:" >&2
        echo "  export PATH=\"${INSTALL_DIR}:\$PATH\"" >&2
    fi
}
ensure_path

"${INSTALL_DIR}/${BINARY}" skills install --force --dir "${SKILLS_DIR}" \
    || fail "skill installation failed"
echo "install: skills -> ${SKILLS_DIR}"
echo "install: version: $("${INSTALL_DIR}/${BINARY}" version --format text 2>&1 | head -1)"
echo "install: installed skills:"
"${INSTALL_DIR}/${BINARY}" skills list --format text 2>/dev/null || true
echo "install: done. Open a new terminal or run 'source ${HOME}/.zshrc' if ${BINARY} is not found."

#!/usr/bin/env bash
# Verify the release identity parser without touching the real checkout.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
fixture="$(mktemp -d)"
trap 'rm -rf "${fixture}"' EXIT
mkdir -p "${fixture}/scripts"
cp "${repo_root}/scripts/get_version.sh" "${fixture}/scripts/"
printf '0.9.1\n' > "${fixture}/VERSION"
printf '2936e44049cb63671a4c3d561b6338b991efe53f\n' > "${fixture}/UPSTREAM_COMMIT"
printf 'weknora-plus-v0.9.1-r34\n' > "${fixture}/RELEASE_TAG"

expect_contains() {
    local haystack="$1" needle="$2" label="$3"
    if ! grep -Fq "${needle}" <<< "${haystack}"; then
        echo "FAIL: ${label} is missing ${needle}" >&2
        exit 1
    fi
}

json="$(cd "${fixture}" && bash scripts/get_version.sh json)"
expect_contains "${json}" '"release_tag": "weknora-plus-v0.9.1-r34"' "release tag"
expect_contains "${json}" '"release_version": "0.9.1-r34"' "release version"
expect_contains "${json}" '"upstream_version": "0.9.1"' "upstream version"
expect_contains "${json}" '"upstream_commit": "2936e44049cb63671a4c3d561b6338b991efe53f"' "upstream commit"

rc_json="$(cd "${fixture}" && WEKNORA_RELEASE_TAG=weknora-plus-v0.9.1-r34-rc.1 bash scripts/get_version.sh json)"
expect_contains "${rc_json}" '"release_tag": "weknora-plus-v0.9.1-r34-rc.1"' "rc release tag"
expect_contains "${rc_json}" '"release_version": "0.9.1-r34-rc.1"' "rc release version"

if (cd "${fixture}" && WEKNORA_RELEASE_TAG=weknora-plus-v0.9.2-r34 bash scripts/get_version.sh env) >/dev/null 2>&1; then
    echo "FAIL: accepted a tag whose upstream version differs from VERSION" >&2
    exit 1
fi

no_tag="$(mktemp -d)"
trap 'rm -rf "${fixture}" "${no_tag}"' EXIT
mkdir -p "${no_tag}/scripts"
cp "${repo_root}/scripts/get_version.sh" "${no_tag}/scripts/"
printf '0.9.1\n' > "${no_tag}/VERSION"
fallback="$(cd "${no_tag}" && bash scripts/get_version.sh env)"
expect_contains "${fallback}" 'RELEASE_TAG=v0.9.1' "fallback release tag"
expect_contains "${fallback}" 'RELEASE_VERSION=0.9.1' "fallback release version"

# Docker builds have no .git and pass the commit through the environment.
explicit_sha="0123456789abcdef0123456789abcdef01234567"
explicit="$(cd "${fixture}" && COMMIT_ID="${explicit_sha}" bash scripts/get_version.sh json)"
expect_contains "${explicit}" "\"commit_id\": \"${explicit_sha}\"" "explicit COMMIT_ID"

ci_sha="89abcdef0123456789abcdef0123456789abcdef"
ci="$(cd "${fixture}" && GITHUB_SHA="${ci_sha}" bash scripts/get_version.sh json)"
expect_contains "${ci}" "\"commit_id\": \"${ci_sha}\"" "GITHUB_SHA fallback"

echo "get_version tests passed"

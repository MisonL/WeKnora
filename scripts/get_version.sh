#!/bin/bash
# Unified build identity for WeKnora-Plus.
#
# VERSION keeps the upstream baseline (for example 0.9.1). RELEASE_TAG is the
# fork release identity (for example weknora-plus-v0.9.1-r34). Downstream
# consumers that need a comparable version use RELEASE_VERSION, which is the
# release tag without the weknora-plus-v prefix.
set -euo pipefail

UPSTREAM_VERSION="unknown"
UPSTREAM_COMMIT="unknown"
RELEASE_TAG=""
RELEASE_VERSION="unknown"
RELEASE_SEQUENCE=""
# Docker builds have no .git; the Dockerfile exports COMMIT_ID for make.
COMMIT_ID_EXPLICIT="${COMMIT_ID:-}"
COMMIT_ID="unknown"
COMMIT_SHORT="unknown"
EDITION="${EDITION:-standard}"
BUILD_TIME="unknown"
GO_VERSION="unknown"

# Resolve build metadata against this checkout even when called from another directory.
cd "$(dirname "${BASH_SOURCE[0]}")/.." || exit 1

if [ -f "VERSION" ]; then
    UPSTREAM_VERSION=$(tr -d '\n\r' < VERSION)
    [[ "${UPSTREAM_VERSION}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
        echo "VERSION must be X.Y.Z" >&2; exit 1; }
fi
if [ -f "UPSTREAM_COMMIT" ]; then
    UPSTREAM_COMMIT=$(tr -d '\n\r' < UPSTREAM_COMMIT)
    [[ "${UPSTREAM_COMMIT}" =~ ^[0-9a-f]{40}$ ]] || {
        echo "UPSTREAM_COMMIT must be a full 40-character SHA" >&2; exit 1; }
fi
if [ -f "RELEASE_TAG" ]; then
    RELEASE_TAG=$(tr -d '\n\r' < RELEASE_TAG)
fi

# An explicit tag wins for exceptional builds (for example a local verification
# build). Release builds use the tracked RELEASE_TAG file.
if [ -n "${WEKNORA_RELEASE_TAG:-}" ]; then
    RELEASE_TAG="${WEKNORA_RELEASE_TAG}"
fi

# A checkout without RELEASE_TAG can still derive an exact fork tag.
if [ -z "${RELEASE_TAG}" ] && command -v git >/dev/null 2>&1; then
    RELEASE_TAG=$(git describe --tags --exact-match --match 'weknora-plus-v*' 2>/dev/null || true)
fi

if [ -z "${RELEASE_TAG}" ]; then
    # Development build: keep the upstream-compatible version and avoid
    # pretending this is a published release.
    RELEASE_TAG="v${UPSTREAM_VERSION}"
    RELEASE_VERSION="${UPSTREAM_VERSION}"
else
    fork_tag_re='^weknora-plus-v([0-9]+\.[0-9]+\.[0-9]+)-r([0-9]+)(-rc\.[0-9]+)?$'
    upstream_tag_re='^v([0-9]+\.[0-9]+\.[0-9]+)$'
    if [[ "${RELEASE_TAG}" =~ ${fork_tag_re} ]]; then
        tag_upstream="${BASH_REMATCH[1]}"
        RELEASE_SEQUENCE="${BASH_REMATCH[2]}"
        if [ "${tag_upstream}" != "${UPSTREAM_VERSION}" ]; then
            echo "release tag ${RELEASE_TAG} targets upstream ${tag_upstream}, but VERSION is ${UPSTREAM_VERSION}" >&2
            exit 1
        fi
        RELEASE_VERSION="${RELEASE_TAG#weknora-plus-v}"
    elif [[ "${RELEASE_TAG}" =~ ${upstream_tag_re} ]]; then
        RELEASE_VERSION="${BASH_REMATCH[1]}"
    else
        echo "invalid release tag ${RELEASE_TAG}; expected weknora-plus-v<X.Y.Z>-r<N>[-rc.<N>]" >&2
        exit 1
    fi
fi

# Full commit SHA: OCI revision and /system/info must agree with the Git tag.
# Priority: explicit COMMIT_ID (Docker build arg exported by the Dockerfile),
# then the CI-provided GITHUB_SHA, then the local checkout.
if [ -n "${COMMIT_ID_EXPLICIT}" ] && [ "${COMMIT_ID_EXPLICIT}" != "unknown" ]; then
    COMMIT_ID="${COMMIT_ID_EXPLICIT}"
elif [ -n "${GITHUB_SHA:-}" ]; then
    COMMIT_ID="${GITHUB_SHA}"
elif command -v git >/dev/null 2>&1; then
    COMMIT_ID=$(git rev-parse HEAD 2>/dev/null || echo "unknown")
fi
if [ "${COMMIT_ID}" != "unknown" ]; then
    [[ "${COMMIT_ID}" =~ ^[0-9a-fA-F]{7,64}$ ]] || {
        echo "COMMIT_ID must be a hex SHA" >&2; exit 1; }
    COMMIT_SHORT="${COMMIT_ID:0:7}"
fi

BUILD_TIME=$(date -u '+%Y-%m-%d %H:%M:%S UTC')
if command -v go >/dev/null 2>&1; then
    GO_VERSION=$(go version 2>/dev/null || echo "unknown")
fi

# Output formats. VERSION remains an alias for RELEASE_VERSION so existing
# build consumers keep working while the new fields are adopted.
case "${1:-env}" in
    "env")
        echo "VERSION=${RELEASE_VERSION}"
        echo "UPSTREAM_VERSION=${UPSTREAM_VERSION}"
        echo "UPSTREAM_COMMIT=${UPSTREAM_COMMIT}"
        echo "RELEASE_TAG=${RELEASE_TAG}"
        echo "RELEASE_VERSION=${RELEASE_VERSION}"
        echo "RELEASE_SEQUENCE=${RELEASE_SEQUENCE}"
        echo "COMMIT_ID=${COMMIT_ID}"
        echo "COMMIT_SHORT=${COMMIT_SHORT}"
        echo "EDITION=${EDITION}"
        echo "BUILD_TIME=\"${BUILD_TIME}\""
        echo "GO_VERSION=\"${GO_VERSION}\""
        ;;
    "json")
        cat << EOF
{
  "version": "${RELEASE_VERSION}",
  "upstream_version": "${UPSTREAM_VERSION}",
  "upstream_commit": "${UPSTREAM_COMMIT}",
  "release_tag": "${RELEASE_TAG}",
  "release_version": "${RELEASE_VERSION}",
  "release_sequence": "${RELEASE_SEQUENCE}",
  "commit_id": "${COMMIT_ID}",
  "commit_short": "${COMMIT_SHORT}",
  "edition": "${EDITION}",
  "build_time": "${BUILD_TIME}",
  "go_version": "${GO_VERSION}"
}
EOF
        ;;
    "docker-args")
        echo "--build-arg VERSION_ARG=${RELEASE_VERSION}"
        echo "--build-arg RELEASE_TAG_ARG=${RELEASE_TAG}"
        echo "--build-arg RELEASE_VERSION_ARG=${RELEASE_VERSION}"
        echo "--build-arg UPSTREAM_VERSION_ARG=${UPSTREAM_VERSION}"
        echo "--build-arg UPSTREAM_COMMIT_ARG=${UPSTREAM_COMMIT}"
        echo "--build-arg COMMIT_ID_ARG=${COMMIT_ID}"
        echo "--build-arg BUILD_TIME_ARG=${BUILD_TIME}"
        echo "--build-arg GO_VERSION_ARG=${GO_VERSION}"
        ;;
    "ldflags")
        echo "-X 'github.com/Tencent/WeKnora/internal/handler.Version=${RELEASE_VERSION}' -X 'github.com/Tencent/WeKnora/internal/handler.ReleaseTag=${RELEASE_TAG}' -X 'github.com/Tencent/WeKnora/internal/handler.UpstreamVersion=${UPSTREAM_VERSION}' -X 'github.com/Tencent/WeKnora/internal/handler.UpstreamCommit=${UPSTREAM_COMMIT}' -X 'github.com/Tencent/WeKnora/internal/handler.Edition=${EDITION}' -X 'github.com/Tencent/WeKnora/internal/handler.CommitID=${COMMIT_ID}' -X 'github.com/Tencent/WeKnora/internal/handler.BuildTime=${BUILD_TIME}' -X 'github.com/Tencent/WeKnora/internal/handler.GoVersion=${GO_VERSION}'"
        ;;
    "info")
        echo "release:  ${RELEASE_TAG}"
        echo "version:  ${RELEASE_VERSION}"
        echo "upstream: ${UPSTREAM_VERSION} (${UPSTREAM_COMMIT})"
        echo "edition:  ${EDITION}"
        echo "commit:   ${COMMIT_ID}"
        echo "built:    ${BUILD_TIME}"
        echo "go:       ${GO_VERSION}"
        ;;
    *)
        echo "usage: $0 [env|json|docker-args|ldflags|info]" >&2
        exit 1
        ;;
esac

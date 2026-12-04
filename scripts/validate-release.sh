#!/usr/bin/env bash
# Validate a WeKnora-Plus release before it is published or promoted.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${repo_root}"

die() {
    echo "validate-release: $*" >&2
    exit 1
}

tag_re='^weknora-plus-v([0-9]+\.[0-9]+\.[0-9]+)-r([0-9]+)(-rc\.[0-9]+)?$'
mode="tag"
target=""

case "${1:-}" in
    --tag) mode="tag"; target="${2:-}" ;;
    --promote) mode="promote"; target="${2:-}" ;;
    --rollback) mode="rollback"; target="${2:-}" ;;
    --images) mode="images"; target="${2:-}" ;;
    *)
        echo "usage: $0 --tag <tag> | --promote <rc-tag> | --rollback <previous-tag> | --images <tag>" >&2
        exit 1
        ;;
esac
[ -n "${target}" ] || die "missing tag argument"

parse_tag() {
    local tag="$1"
    [[ "${tag}" =~ ${tag_re} ]] || die "invalid tag ${tag}; expected weknora-plus-v<X.Y.Z>-r<N>[-rc.<N>]"
    TAG_UPSTREAM="${BASH_REMATCH[1]}"
    TAG_SEQ="${BASH_REMATCH[2]}"
    TAG_RC="${BASH_REMATCH[3]:-}"
    TAG_BASE="weknora-plus-v${TAG_UPSTREAM}-r${TAG_SEQ}"
}

max_published_sequence() {
    local max=0 tag n
    while IFS= read -r tag; do
        [ -n "${tag}" ] || continue
        [ "${tag}" = "${target}" ] && continue
        # rc tags end in -rc.N and are intentionally excluded from the
        # monotonic check; they share the sequence of their base release.
        [[ "${tag}" =~ -r([0-9]+)$ ]] || continue
        n="${BASH_REMATCH[1]}"
        if (( n > max )); then max="${n}"; fi
    done < <(git tag -l 'weknora-plus-v*-r*' 'v*-oss-sts-r*')
    echo "${max}"
}

previous_release_tag() {
    local current_seq="$1" best="" best_seq=0 tag n
    while IFS= read -r tag; do
        [ -n "${tag}" ] || continue
        [[ "${tag}" =~ -r([0-9]+)$ ]] || continue
        n="${BASH_REMATCH[1]}"
        if (( n < current_seq && n > best_seq )); then
            best="${tag}"
            best_seq="${n}"
        fi
    done < <(git tag -l 'weknora-plus-v*-r*' 'v*-oss-sts-r*')
    echo "${best}"
}

check_migrations() {
    local previous="$1"
    if [ -z "${previous}" ]; then
        echo "validate-release: no previous release tag; migration diff skipped" >&2
        return 0
    fi
    if git diff --name-only "${previous}..HEAD" -- migrations | grep -q .; then
        echo "validate-release: migrations changed since ${previous}; UPGRADE.md full-state gate is required" >&2
        return 2
    fi
    echo "validate-release: no migration changes since ${previous}; image-only rollback is possible"
}

check_images() {
    local tag="$1" commit="$2" label_version label_revision
    for image in ${APP_IMAGE:-} ${UI_IMAGE:-} ${DOCREADER_IMAGE:-}; do
        [ -n "${image}" ] || continue
        command -v docker >/dev/null 2>&1 || die "docker is required for --images"
        label_version="$(docker image inspect "${image}" --format '{{index .Config.Labels "org.opencontainers.image.version"}}' 2>/dev/null || true)"
        label_revision="$(docker image inspect "${image}" --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' 2>/dev/null || true)"
        [ "${label_version}" = "${tag}" ] || die "${image} version label is '${label_version}', want ${tag}"
        [ "${label_revision}" = "${commit}" ] || die "${image} revision label is '${label_revision}', want ${commit}"
    done
}

case "${mode}" in
    tag)
        parse_tag "${target}"
        git rev-parse --verify "${target}^{commit}" >/dev/null 2>&1 || die "tag ${target} does not exist"
        tag_commit="$(git rev-parse "${target}^{commit}")"
        head_commit="$(git rev-parse HEAD)"
        [ "${tag_commit}" = "${head_commit}" ] || die "tag ${target} points to ${tag_commit}, HEAD is ${head_commit}"

        file_tag="$(tr -d '\n\r' < RELEASE_TAG)"
        [ "${file_tag}" = "${TAG_BASE}" ] || die "RELEASE_TAG is '${file_tag}', want ${TAG_BASE}"

        upstream_version="$(tr -d '\n\r' < VERSION)"
        [ "${TAG_UPSTREAM}" = "${upstream_version}" ] || die "tag targets upstream ${TAG_UPSTREAM}, VERSION is ${upstream_version}"

        max_seq="$(max_published_sequence)"
        [ "${TAG_SEQ}" -gt "${max_seq}" ] || die "r${TAG_SEQ} is not greater than the highest published r${max_seq}"

        grep -Fq "${TAG_BASE}" RELEASES.md || die "RELEASES.md has no entry for ${TAG_BASE}"
        grep -Fq "r${TAG_SEQ}" CHANGELOG.md || die "CHANGELOG.md has no entry for r${TAG_SEQ}"
        [ -s UPGRADE.md ] || die "UPGRADE.md is missing"

        previous="$(previous_release_tag "${TAG_SEQ}")"
        check_migrations "${previous}" || exit 2
        check_images "${TAG_BASE}" "${tag_commit}"
        echo "validate-release: ${target} is valid"
        ;;
    promote)
        parse_tag "${target}"
        [ -n "${TAG_RC}" ] || die "--promote expects an rc tag"
        git rev-parse --verify "${TAG_BASE}^{commit}" >/dev/null 2>&1 || die "base tag ${TAG_BASE} does not exist"
        rc_commit="$(git rev-parse "${target}^{commit}")"
        base_commit="$(git rev-parse "${TAG_BASE}^{commit}")"
        [ "${rc_commit}" = "${base_commit}" ] || die "${target} and ${TAG_BASE} point to different commits"
        echo "validate-release: ${target} can be promoted to ${TAG_BASE} (${base_commit})"
        ;;
    rollback)
        parse_tag "${target}"
        check_migrations "${target}" || exit 2
        ;;
    images)
        parse_tag "${target}"
        git rev-parse --verify "${target}^{commit}" >/dev/null 2>&1 || die "tag ${target} does not exist"
        check_images "${target}" "$(git rev-parse "${target}^{commit}")"
        echo "validate-release: images match ${target}"
        ;;
esac

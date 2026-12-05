#!/usr/bin/env bash
# Guard user-visible links and release names against drifting back to the
# pre-rename fork. History files (FORK.md, RELEASES.md, CHANGELOG.md) keep old
# names on purpose, so they are excluded.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${repo_root}"

fail=0

report() {
    echo "check-brand-links: $*" >&2
    fail=1
}

# Old fork repository URLs outside the history files.
if git grep -nE 'github\.com/MisonL/WeKnora([^A-Za-z-]|$)|Mison/WeKnora([^A-Za-z-]|$)' -- \
    . ':!FORK.md' ':!RELEASES.md' ':!CHANGELOG.md' ':!scripts/check-brand-links.sh' >&2; then
    report "old fork repository URL found"
fi

# Old pre-Plus tag prefix in current-facing files. UPGRADE.md is excluded on
# purpose: it documents the legacy r33 rollback path, which must keep the old
# tag spelled out.
if git grep -n 'v0\.9\.1-oss-sts-r' -- \
    README.md README_CN.md README_JA.md README_KO.md \
    .github deploy helm scripts docker-compose.yml docs \
    ':!FORK.md' ':!RELEASES.md' ':!CHANGELOG.md' >&2; then
    report "old release tag prefix found in current-facing files"
fi

# Protocol header names and other machine-readable identifiers are part of the
# wire contract, not user-facing branding. Renaming X-WeKnora-* to X-WeKnora-Plus-*
# silently breaks client/server interop (see embed_webhook signature header).
if git grep -nE 'X-WeKnora-Plus|localStorage\.[a-zA-Z]*[gG]et\("weknora-plus' -- \
    . ':!scripts/check-brand-links.sh' >&2; then
    report "branded rename leaked into a protocol header or storage key"
fi

# A blind WeKnora -> WeKnora-Plus sed applied over already-renamed text
# produces WeKnora-Plus-Plus / plus-v...-Plus. No legitimate string doubles.
if git grep -niE 'plus-plus' -- . ':!scripts/check-brand-links.sh' >&2; then
    report "double-Plus rename artifact found"
fi

# Swagger metadata must carry the fork name; docs/swagger* are generated from
# cmd/server/main.go, so a stale generation in any of the three artifacts is a
# real drift signal.
if ! grep -q 'WeKnora-Plus API' docs/docs.go; then
    report "docs/docs.go swagger title is not WeKnora-Plus"
fi
if ! grep -q 'WeKnora-Plus API' docs/swagger.yaml; then
    report "docs/swagger.yaml title is not WeKnora-Plus"
fi
if ! grep -qF '"title": "WeKnora-Plus API"' docs/swagger.json; then
    report "docs/swagger.json title is not WeKnora-Plus"
fi

# Website docs must send edit/social/clone traffic to the fork; the Go module
# import strings inside website-docs prose legitimately stay Tencent/WeKnora.
if ! grep -q "const repo = 'https://github.com/MisonL/WeKnora-Plus'" website-docs/.vitepress/config.mts; then
    report "website-docs vitepress repo anchor is not the fork"
fi
if git grep -nE 'git clone (https://github\.com/|git@github\.com:)Tencent/WeKnora' -- website-docs >&2; then
    report "website-docs instructs cloning the upstream repository"
fi

exit "${fail}"

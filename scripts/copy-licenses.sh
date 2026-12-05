#!/usr/bin/env bash
set -euo pipefail

# Assemble notices and verified corresponding source for backend/desktop releases.
#
# Usage:
#   copy-licenses.sh [--static] [--extras DIR] DESTINATION_DIRECTORY
#
# --static  copy the license texts and third-party notices without downloading
#           Go module source archives. Used by images that do not have a Go
#           toolchain (UI, docreader) and by source-only distributions.
# --extras  copy an additional directory (for example npm/Python inventory)
#           under licenses/extras/.
if [ "$#" -lt 1 ] || [ "$#" -gt 4 ]; then
    echo "Usage: $0 [--static] [--extras DIR] DESTINATION_DIRECTORY" >&2
    exit 1
fi

static=0
extras=""
license_dest=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --static)
            static=1
            shift
            ;;
        --extras)
            [ "$#" -ge 2 ] || { echo "--extras requires a directory" >&2; exit 1; }
            extras="$2"
            shift 2
            ;;
        -*)
            echo "Unknown option: $1" >&2
            exit 1
            ;;
        *)
            [ -z "${license_dest}" ] || { echo "Unexpected argument: $1" >&2; exit 1; }
            license_dest="$1"
            shift
            ;;
    esac
done
[ -n "${license_dest}" ] || { echo "Usage: $0 [--static] [--extras DIR] DESTINATION_DIRECTORY" >&2; exit 1; }

license_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [ "${static}" -eq 1 ]; then
    bash "${license_root}/scripts/check-license-bundle.sh" --static
else
    bash "${license_root}/scripts/check-license-bundle.sh"
fi

source_stage=""
if [ "${static}" -eq 0 ]; then
    # Use Go's module cache and configured GOPROXY, including offline cache hits.
    # Archives are release inputs, not files vendored in the source repository.
    source_stage="$(mktemp -d)"
    trap 'rm -rf "${source_stage}"' EXIT
    module_cache="$(cd "${license_root}" && go env GOMODCACHE)"
    while read -r module_name module_version _checksum; do
        (cd "${license_root}" && go mod download "${module_name}@${module_version}")
        cp "${module_cache}/cache/download/${module_name}/@v/${module_version}.zip" \
            "${source_stage}/${module_name##*/}-${module_version}.zip"
    done < "${license_root}/licenses/sources/modules.tsv"
    bash "${license_root}/scripts/check-license-bundle.sh" "${source_stage}"
fi

mkdir -p "${license_dest}/licenses"
cp "${license_root}/LICENSE" "${license_root}/NOTICE" "${license_root}/THIRD_PARTY_NOTICES.md" "${license_dest}/"
cp -R "${license_root}/licenses/." "${license_dest}/licenses/"
if [ -n "${extras}" ]; then
    mkdir -p "${license_dest}/licenses/extras"
    cp -R "${extras}/." "${license_dest}/licenses/extras/"
fi
if [ -n "${source_stage}" ]; then
    cp "${source_stage}/"*.zip "${license_dest}/licenses/sources/"
fi

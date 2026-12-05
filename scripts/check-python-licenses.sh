#!/usr/bin/env bash
# Check the docreader Python dependency licenses against the allowlist.
#
# Requires uv (already used by the docreader image and CI). The inventory is
# printed and optionally written to licenses/python-inventory.txt.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
allowlist="${repo_root}/licenses/python-allowlist.txt"
inventory="${repo_root}/licenses/python-inventory.txt"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

cd "${repo_root}/docreader"
uv sync --locked --no-dev
uv run --with pip-licenses==5.0.0 pip-licenses --format=json --with-license-file --no-license-path > "${tmp}/licenses.json"

# The checker resolves pip-licenses UNKNOWN entries through importlib.metadata,
# so it must run inside the project environment (uv run), not system python3.
uv run --with pip-licenses==5.0.0 python - "${tmp}/licenses.json" "${allowlist}" "${inventory}" <<'PY'
import json
import sys
import importlib.metadata as importlib_metadata

licenses_path, allowlist_path, inventory_path = sys.argv[1:4]
allowed = [
    line.strip().lower()
    for line in open(allowlist_path, encoding='utf-8')
    if line.strip() and not line.strip().startswith('#')
]
# Tokens from allowlist entries that name a GPL/AGPL family. A copyleft license
# must match one of these long-form tokens (not a generic family like LGPL) to
# pass the GPL guard, so listed exceptions never whitelist the whole family.
copyleft_tokens = [t for t in allowed if ('affero' in t or 'agpl' in t or 'general public license' in t) and 'lesser' not in t]


def resolve_metadata_license(name):
    """Fallback when pip-licenses reports UNKNOWN: read the distribution
    metadata directly (PEP 639 License-Expression, legacy License field,
    then License classifiers)."""
    try:
        metadata = importlib_metadata.metadata(name)
    except importlib_metadata.PackageNotFoundError:
        return ''
    expression = (metadata.get('License-Expression') or '').strip()
    if expression and expression.upper() != 'UNKNOWN':
        return expression
    legacy = (metadata.get('License') or '').strip()
    if legacy and legacy.upper() != 'UNKNOWN':
        return legacy
    for classifier in metadata.get_all('Classifier') or []:
        if classifier.startswith('License ::'):
            return classifier.rsplit('::', 1)[-1].strip()
    # Some wheels (docx2txt 0.9) carry only License-File metadata. Read the
    # beginning of that file through the distribution reader; whatever text it
    # yields still faces the GPL guard and the allowlist below.
    try:
        dist = importlib_metadata.distribution(name)
        wanted = [
            entry.rsplit('/', 1)[-1]
            for entry in (metadata.get_all('License-File') or [])
        ]
        for member in dist.files or []:
            if wanted and member.name in wanted:
                try:
                    text = dist.locate_file(str(member)).read_text(
                        encoding='utf-8', errors='replace')
                except OSError:
                    continue
                if text.strip():
                    return text[:2048]
    except importlib_metadata.PackageNotFoundError:
        pass
    return ''


entries = json.load(open(licenses_path, encoding='utf-8'))
failures = []
inventory = []

for entry in entries:
    name = entry.get('Name', '?')
    version = entry.get('Version', '?')
    license_text = (entry.get('License') or '').strip()
    if not license_text or license_text.upper() == 'UNKNOWN':
        license_text = resolve_metadata_license(name)
    lowered = license_text.lower()
    # Keep the evidence line readable when the fallback returned a license file
    # body rather than a short identifier.
    display_text = ' '.join(license_text.split())
    if len(display_text) > 80:
        display_text = display_text[:77] + '...'

    if not license_text:
        failures.append(f'{name}@{version}: missing license')
        continue
    if 'gpl' in lowered and 'lgpl' not in lowered and not any(t in lowered for t in copyleft_tokens):
        failures.append(f'{name}@{version}: {display_text}')
        continue
    if not any(token in lowered for token in allowed):
        failures.append(f'{name}@{version}: {display_text}')
        continue

    inventory.append(f'{name}@{version}\t{display_text}')

with open(inventory_path, 'w', encoding='utf-8') as handle:
    handle.write('\n'.join(sorted(inventory)) + '\n')

print(f'checked {len(entries)} Python packages; {len(failures)} failure(s)')
print('\n'.join(sorted(inventory)))

if failures:
    print('\nDisallowed or unknown Python licenses:', file=sys.stderr)
    for failure in failures:
        print(f'  {failure}', file=sys.stderr)
    sys.exit(1)
PY

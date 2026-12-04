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

python3 - "${tmp}/licenses.json" "${allowlist}" "${inventory}" <<'PY'
import json
import sys

licenses_path, allowlist_path, inventory_path = sys.argv[1:4]
allowed = [
    line.strip().lower()
    for line in open(allowlist_path, encoding='utf-8')
    if line.strip() and not line.strip().startswith('#')
]

entries = json.load(open(licenses_path, encoding='utf-8'))
failures = []
inventory = []

for entry in entries:
    name = entry.get('Name', '?')
    version = entry.get('Version', '?')
    license_text = (entry.get('License') or '').strip()
    lowered = license_text.lower()

    if not license_text:
        failures.append(f'{name}@{version}: missing license')
        continue
    if 'gpl' in lowered and 'lgpl' not in lowered:
        failures.append(f'{name}@{version}: {license_text}')
        continue
    if not any(token in lowered for token in allowed):
        failures.append(f'{name}@{version}: {license_text}')
        continue

    inventory.append(f'{name}@{version}\t{license_text}')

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

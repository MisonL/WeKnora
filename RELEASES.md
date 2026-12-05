# WeKnora-Plus release ledger

Append-only. Every production release gets one row. Tag and image names are
identical: `weknora-plus-v<upstream>-r<N>`. `rN` is global and monotonic; it is
never reused, including after a failed candidate.

| rN | Git tag | Date | Commit | Upstream | Upstream commit | App image digest | UI image digest | Docreader digest | DB version | Rollback | Notes |
|---|---|---|---|---|---|---|---|---|---|---|---|
| r30 | `v0.9.1-oss-sts-r30` | 2026-12-01 | `81290d217` | 0.9.1 | not recorded | not recorded | not recorded | `v0.9.0` | 140 | r29 | Pre-Plus naming; four review rounds and upload admission. |
| r31 | `v0.9.1-oss-sts-r31` | 2026-12-02 | `392043ba5` | 0.9.1 | not recorded | not recorded | not recorded | `v0.9.0` | 140 | r30 | Tombstone retry, reparse snapshot, log redaction, FAQ editor fixes. |
| r32 | `v0.9.1-oss-sts-r32` | 2026-12-02 | `6bad2d38e` | 0.9.1 | not recorded | not recorded | not recorded | `v0.9.0` | 140 | r31 | COS presign redaction, tombstone vectors, embedding dimension purge. |
| r33 | `v0.9.1-oss-sts-r33` | 2026-12-03 | `785916e03` | 0.9.1 | `2936e4404` | `17dc8ff66b5e7204b57ded5822339ac5f906387cdb64d89b115b6342efb25eeb` (binary) | not recorded | `v0.9.0` | 142 | r32 | Embed visitor HMAC binding; upstream sync 2936e4404; migration 142. |
| r34 | `weknora-plus-v0.9.1-r34` | 2026-12-04 | `a2321a359` | 0.9.1 | `2936e4404` | `sha256:6de0d014e8cd07bbc1a484ddf7bdce146680a7b07a7e358f1924a72d91322133` (local image id) | `sha256:76850869c801539dda5567079aa84447f74327ca9bc3737c2465d7054a01f761` (local image id) | `sha256:70bc66bcf208f75670215619a773f272fb192efe1a6f11813929f11979d78674` (local image id; Nora stays on v0.9.0) | 142 | r33 | WeKnora-Plus rename, release identity, OCI labels, license bundle, CI/Helm/desktop links; staging (nora-stg) verified commit_id injection; GitHub Release published with CLI assets for six platforms (asset revision 2: repacked with fixed installers and canonical checksums; binaries unchanged); desktop/Lite assets pending CI builder fixes; rc and final image tags on the build host point to the same three image IDs with version=final tag and revision a232; no migrations. Post-tag branch commits are release-tooling fixes for the next rN. |

## Recording a release

1. Build the app, UI, and (when rebuilt) docreader images from the tagged commit.
2. Build locally with `scripts/validate-release.sh --images <final-tag>` and
   `APP_IMAGE`/`UI_IMAGE`/`DOCREADER_IMAGE` set; promote only after
   `validate-release.sh --promote <rc-tag>` passes with `PROMOTE_IMAGES` set to
   the three repositories, so rc and final tags are proven to be the same
   image. Record the registry manifest digest when images live in a registry;
   for local-only Nora images record the local image ID and say so.
3. Add the row before pushing the tag; `scripts/validate-release.sh --tag` reads
   this file.
4. Candidates use `weknora-plus-v<upstream>-r<N>-rc.<M>` and share the final
   release identity; record the rc digest in the notes when it is promoted
   without a rebuild.

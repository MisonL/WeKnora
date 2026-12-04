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
| r34 | `weknora-plus-v0.9.1-r34` | 2026-12-03 | pending | 0.9.1 | `2936e4404` | pending | pending | `v0.9.0` | 142 | r33 | WeKnora-Plus rename, release identity, OCI labels, license bundle, CI/Helm/desktop links. No migrations. |

## Recording a release

1. Build the app, UI, and (when rebuilt) docreader images from the tagged commit.
2. Record the full image digest (`sha256:...`, not the short image ID) for each
   published image. For the Nora delta assembly, record the binary SHA-256 as
   well, because the target image is assembled from `FROM` plus copied files.
3. Add the row before pushing the tag; `scripts/validate-release.sh --tag` reads
   this file.
4. Candidates use `weknora-plus-v<upstream>-r<N>-rc.<M>` and share the final
   release identity; record the rc digest in the notes when it is promoted
   without a rebuild.

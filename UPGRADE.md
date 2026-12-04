# WeKnora-Plus upgrade and rollback gate

This gate applies when a release changes the database schema, the storage
layout, credential encryption, the upstream minor/major version, or any state
that an older image cannot read. A release with no migration diff is an
image-only rollback: revert the image tags and restart the app/UI containers.

## Mandatory before an upstream minor or major upgrade

1. **Freeze and record.** Record the current Git tag, image tags and digests,
   database migration version, and the exact upstream commit. Stop writes or
   put the deployment in maintenance mode.
2. **Back up every stateful component at the same point in time:**
   - PostgreSQL or SQLite database (full dump plus migration version).
   - Object storage prefix used by the deployment (documents, images, exports).
   - Vector store / retrieval index, if it is not rebuilt from the database.
   - Redis / Asynq queues and any in-flight task records.
   - `/opt/nora/.env`, compose files, `config/`, prompt templates, and model
     configuration.
   - All encryption keys: `SYSTEM_AES_KEY`, tenant keys, JWT signing keys, and
     IM credential keys. Losing these makes encrypted rows unreadable even with
     a database dump.
3. **Rehearse on staging with a production-shaped, desensitized dump.**
   Run the upgrade, force a failure, restore the old images plus all state, and
   verify login, document retrieval, IM channels, embed sessions, and
   `/system/info` (version, commit, DB version, dirty flag).
4. **Replay fork patches.** Confirm the upstream merge did not drop the
   intentional fork points listed in `FORK.md` (OSS STS, storage gate, IM
   credential encryption, upload admission, tombstone settlement, SSRF guard,
   auth hardening).
5. **Run the compatibility matrix:** CLI/SDK, IM channels, embed visitor
   binding, MCP, OAuth/OIDC, OSS STS, FAQ import/export, and document parsing.
6. **Production cutover:** keep the previous images, apply the backup, run the
   migration with a hard timeout, switch image tags, and smoke-test
   `/system/info`, `/health`, login, and the two WeCom long connections.
7. **Rollback:** restore the previous images and the pre-upgrade database
   backup. Large upstream migrations are usually not downward compatible; do
   not assume the old image can run against the new schema.

## r34 (WeKnora-Plus rename) — image-only rollback

r34 changes branding, release identity, CI, Helm overlays, license packaging,
and deployment defaults. It does not add migrations or change database write
semantics.

- Before deploy: back up `/opt/nora/.env` and record the current r33 image
  tags/digests.
- Upgrade: change `NORA_IMAGE_TAG` and `NORA_UI_IMAGE_TAG`, then
  `bin/nora-up.sh up -d --no-deps app frontend`. `DOCREADER_IMAGE` stays
  pinned unless a separate docreader rebuild is authorized.
- Rollback: restore the two tag variables, run the same command, and verify
  `/system/info` reports r33 and the DB version is still 142.
- Gate check: `scripts/validate-release.sh --rollback v0.9.1-oss-sts-r33`
  must report no migration diff. If it reports a diff, stop and use the full
  state-restore procedure above.

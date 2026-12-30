# Release matrix

The release workflow builds the frontend once, then runs each configured Go target on its own Linux runner. `CGO_ENABLED=0` permits cross-compilation. The target matrix is read from `.goreleaser.yaml`, including its exclusions; simple releases select Linux amd64 only.

Each build uses GoReleaser OSS in snapshot mode with the selected release version and one target. Archive naming, bundled files, Go flags and release templates remain in the existing GoReleaser configurations. Every archive is accompanied by its source commit, target, version and SHA256. The publishing job verifies the complete matrix before building images or publishing. It uses GoReleaser's `extra_files` support to publish existing archives and checksums, with builds disabled. No Pro license is needed.

Go caches are isolated by target and refreshed on each source commit, with fallback to the preceding target cache. Save uses the original restore key, even if a build hook changes `go.sum`. GitHub Release still hosts the published archives and checksums. The publishing job extracts only the regular Linux binary from each verified archive and restores its executable permission before constructing Docker contexts. QEMU remains limited to runtime-image instructions. DockerHub images are omitted when its credentials are absent; GHCR is always retained. Simple mode still publishes only the amd64 GHCR image and the simple release description.

A tag push is rejected in `prepare`, before anything is built or published, unless `backend/cmd/server/VERSION` at the tagged commit already equals the tag version: commit the VERSION bump first, then tag that commit. Source builds of the tag (`go build`, GitHub source archives, Docker builds without `.git`) embed that file. To re-release an older tag created before this rule, run the workflow manually with `allow_version_mismatch=true`; it then emits a warning and builds with the tag version.

All build jobs use the commit resolved by `prepare`, including a manual release's selected tag. Each consumer checks out release tools directly at the workflow SHA. The validated version is passed as a job output. Shared storage never supplies release scripts or VERSION. The workflow serializes release runs to prevent simultaneous updates to moving image tags.

## Private intermediate artifacts

The release action accepts only `shiyi-work/sub2api` (repository ID `1503367311`) on `main` and `v*` tags for push and manual events. Configure `S3_ARTIFACT_BUCKET=shiyi-work-repos-apse1`, `S3_ARTIFACT_REGION=ap-southeast-1` and the project OIDC role in `S3_ARTIFACT_ROLE_ARN` together, after approval. GitHub-hosted jobs use short-lived credentials. Never copy credentials from instance 225, whose attachment grants bucket-wide access.

Every object uses `sub2api/v1/1503367311/<run-id>/<attempt>/<name>.zip`. Scope object reads, writes, tagging and multipart aborts to this project's path. Lightsail uploads use the private `bucket-owner-full-control` canned ACL. Allow `s3:PutObjectAcl` only with that exact `s3:x-amz-acl` value. Restrict bucket listing using `s3:prefix` matching `sub2api/v1/1503367311/*`. The prefix alone provides no authorization. Do not list the bucket root, access other projects or grant deletion for transfers. Complete any in-flight runs before switching destinations. Retries read only this run's keys in the configured bucket.

Build and publish jobs have no OIDC permission. They use one-day GitHub artifacts for the handoff to and from the isolated transfer job. The producer sends each artifact ID and ZIP SHA-256 together with the source and workflow commits through job outputs. The relay validates these bindings before any S3 request. The transfer job downloads those IDs, validates the full set, uploads to S3, checks both workflow and application commits, then reads back and verifies every ZIP before forwarding it. Consumers recheck the original producer digests before extraction. Retry failed jobs within the one-day handoff window to reuse matching bytes from the same run. Rebuilding can change ZIP timestamps and digests. Missing handoffs or mismatches stop the run.

Uploads are limited to compiled web assets, platform archives with their manifests, and dry-run reports. Non-binary files in a platform archive must match the selected source commit byte for byte. Only reviewed release contents may be transferred. Check sample templates included by GoReleaser before authorizing a release. Exclude credentials, private keys, raw operational configuration, logs and unapproved data. File checks cannot classify arbitrary embedded content.

The 5 GB plan is shared across projects and object versions. The single-archive size guard cannot determine remaining capacity. Confirm a storage budget and an approved project-scoped retention process before use.

Run transfer and workflow tests **offline** from the repository root with Python 3.12 and the release tools' pinned PyYAML installed.

```bash
python -B -m unittest discover -s .github/actions/s3-artifact -p 'test_*.py' -v
```

The manual `verify-s3.yml` check runs only on the authority's main branch. It sends a fixed synthetic page through the real OIDC path without building or publishing any application. Run only with approval. Remove only the exact synthetic object version after verification, using a separate authorized session.

## Validate without publication

A workflow dry run still requests an OIDC session and uploads private artifacts. It requires explicit authorization for those operations.

Run the workflow on `main` with a release tag, `main` or a full commit SHA already in the history of the authority’s main branch. The read-only prepare job rejects forks, arbitrary branches, unmerged targets and moved tag references before any job with OIDC permission starts. For a tag-triggered workflow the requested tag must match the workflow ref and commit.

```bash
gh workflow run release.yml --repo shiyi-work/sub2api --ref main \
  -f tag=main -f dry_run=true -f simple_release=false
```

A dry run builds all selected archives and both runtime images, verifies artifact provenance and produces the final checksum file. It exports images locally as OCI archives instead of pushing them. It skips registry logins, GitHub Release publication, DockerHub description updates, and Telegram notifications. Test the simple path separately with `simple_release=true`.

The workflow requests three days of retention for `release-dry-run-report.zip` and one day for build artifacts. The `retention` tag alone does not expire objects or older versions. Compare job start/end times, GoReleaser's build duration and cache restore results. Do not present an initial cold-cache run as a warmed-cache benchmark; publishing network time is not measured by dry runs.

Helper checks:

```bash
python -m pip install -r .github/release-tools/requirements-release.txt
python -m unittest discover -s .github/release-tools -p 'test_release_matrix.py'
bash -n .github/release-tools/release-images.sh
```

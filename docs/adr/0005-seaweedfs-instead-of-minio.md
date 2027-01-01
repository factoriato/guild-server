# 0005: SeaweedFS instead of MinIO for local object storage

Status: accepted, 1 Jan 2027.

## Context
IMPLEMENTATION_PROMPT §4 names MinIO as the local S3-compatible store. MinIO no longer publishes container images: `minio/minio`, `quay.io/minio/minio` and the Bitnami image have no pullable tags as of 1 Jan 2027, and the server is distributed as source only. A self-hosting kit that depends on an image we'd have to build and maintain ourselves is a liability.

## Decision
- Compose uses **SeaweedFS** (`chrislusf/seaweedfs`, Apache-2.0, pinned version) as a single node with its S3 gateway on port 8333.
- Guild talks to object storage only through the S3 API (`internal/objstore`, using the Apache-2.0 `minio-go` client library, which works with any S3 endpoint). Customers can point `GUILD_S3_ENDPOINT` at AWS S3, GCS (S3 interoperability), Cloudflare R2, Garage or their own MinIO build instead.
- The storage design (buckets, scoped keys, lifecycle and the ClickHouse cold tier) is unchanged.

## Consequences
- Bucket lifecycle rules aren't relied on for retention; Guild's own jobs delete expired objects (TECH_SPEC §6.4), which works the same on every S3 implementation.
- CI tests run against SeaweedFS; the export test also covers a second bucket to check cross-endpoint behaviour.

// Package objstore talks to S3-compatible object storage (SeaweedFS in
// Compose, any S3 API in production; ADR 0005).
//
// Every object key starts with "<org>/<game>/<env>/" (TECH_SPEC §3); use Key.
package objstore

import (
	"context"
	"fmt"
	"net/url"
	"path"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Buckets used by Guild (TECH_SPEC §2).
const (
	BucketCrashes = "guild-crashes"
	BucketExports = "guild-exports"
	BucketBackups = "guild-backups"
	// BucketLanternCold is ClickHouse's cold tier (deploy/compose/clickhouse/storage.xml).
	BucketLanternCold = "guild-lantern-cold"
)

// Config for one S3 endpoint.
type Config struct {
	Endpoint  string // e.g. http://objects:8333
	Region    string
	AccessKey string
	SecretKey string
}

// Store wraps a client.
type Store struct {
	Client *minio.Client
}

// Open creates a client. It does not contact the server.
func Open(cfg Config) (*Store, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("object storage endpoint %q is not a URL", cfg.Endpoint)
	}
	c, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       u.Scheme == "https",
		Region:       cfg.Region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return nil, err
	}
	return &Store{Client: c}, nil
}

// EnsureBuckets creates any missing bucket.
func (s *Store) EnsureBuckets(ctx context.Context, buckets ...string) error {
	for _, b := range buckets {
		ok, err := s.Client.BucketExists(ctx, b)
		if err != nil {
			return fmt.Errorf("bucket %s: %w", b, err)
		}
		if !ok {
			if err := s.Client.MakeBucket(ctx, b, minio.MakeBucketOptions{}); err != nil {
				return fmt.Errorf("create bucket %s: %w", b, err)
			}
		}
	}
	return nil
}

// Ping checks that the endpoint answers and the credentials work.
func (s *Store) Ping(ctx context.Context) error {
	_, err := s.Client.ListBuckets(ctx)
	return err
}

// Key builds a scoped object key.
func Key(org, game, env string, parts ...string) string {
	return path.Join(append([]string{org, game, env}, parts...)...)
}

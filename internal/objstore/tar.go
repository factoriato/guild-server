package objstore

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/minio/minio-go/v7"
)

// BackupBuckets are the buckets a backup copies. The ClickHouse cold tier is
// left out: the analytics backup exports table rows, which include cold parts.
var BackupBuckets = []string{BucketCrashes, BucketExports}

// WriteTar streams every object of the buckets to w as a tar archive with
// entries named "<bucket>/<key>". It returns the number of objects written.
func (s *Store) WriteTar(ctx context.Context, w io.Writer, buckets ...string) (int, error) {
	tw := tar.NewWriter(w)
	n := 0
	for _, b := range buckets {
		ok, err := s.Client.BucketExists(ctx, b)
		if err != nil {
			return n, fmt.Errorf("bucket %s: %w", b, err)
		}
		if !ok {
			continue
		}
		for info := range s.Client.ListObjects(ctx, b, minio.ListObjectsOptions{Recursive: true}) {
			if info.Err != nil {
				return n, fmt.Errorf("list %s: %w", b, info.Err)
			}
			obj, err := s.Client.GetObject(ctx, b, info.Key, minio.GetObjectOptions{})
			if err != nil {
				return n, fmt.Errorf("get %s/%s: %w", b, info.Key, err)
			}
			hdr := &tar.Header{Name: b + "/" + info.Key, Mode: 0o600, Size: info.Size, ModTime: info.LastModified, Typeflag: tar.TypeReg}
			if ct := info.ContentType; ct != "" {
				hdr.PAXRecords = map[string]string{"GUILD.content_type": ct}
			}
			if err := tw.WriteHeader(hdr); err != nil {
				obj.Close()
				return n, err
			}
			_, err = io.Copy(tw, obj)
			obj.Close()
			if err != nil {
				return n, fmt.Errorf("read %s/%s: %w", b, info.Key, err)
			}
			n++
		}
	}
	return n, tw.Close()
}

// ReadTar restores objects from a WriteTar archive, creating buckets as
// needed and overwriting objects with the same key.
func (s *Store) ReadTar(ctx context.Context, r io.Reader) (int, error) {
	tr := tar.NewReader(r)
	made := map[string]bool{}
	n := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		bucket, key, ok := strings.Cut(hdr.Name, "/")
		if !ok || key == "" || strings.Contains(key, "..") {
			return n, fmt.Errorf("unexpected entry %q", hdr.Name)
		}
		if !made[bucket] {
			if err := s.EnsureBuckets(ctx, bucket); err != nil {
				return n, err
			}
			made[bucket] = true
		}
		opts := minio.PutObjectOptions{ContentType: hdr.PAXRecords["GUILD.content_type"]}
		if _, err := s.Client.PutObject(ctx, bucket, key, tr, hdr.Size, opts); err != nil {
			return n, fmt.Errorf("put %s: %w", hdr.Name, err)
		}
		n++
	}
}

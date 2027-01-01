//go:build integration

package objstore_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/factoriato/guild-server/internal/testutil"
	"github.com/minio/minio-go/v7"
)

// Backups copy the crash and export buckets and restore them byte for byte.
func TestTarRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _ := testutil.ObjectStore(t)
	src, dst := "guild-crashes", "guild-exports"
	if err := s.EnsureBuckets(ctx, src, dst); err != nil {
		t.Fatal(err)
	}
	prefix := "org_tar/" + strings.ReplaceAll(t.Name(), "/", "_") + "/"
	objs := map[string]string{prefix + "a.json.gz": "crash-a", prefix + "deep/b.json.gz": strings.Repeat("b", 70_000)}
	for k, v := range objs {
		if _, err := s.Client.PutObject(ctx, src, k, strings.NewReader(v), int64(len(v)), minio.PutObjectOptions{ContentType: "application/gzip"}); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	n, err := s.WriteTar(ctx, &buf, src)
	if err != nil || n < len(objs) {
		t.Fatalf("write: %d objects, %v", n, err)
	}
	for k := range objs {
		if err := s.Client.RemoveObject(ctx, src, k, minio.RemoveObjectOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ReadTar(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	for k, want := range objs {
		obj, err := s.Client.GetObject(ctx, src, k, minio.GetObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(obj)
		info, _ := obj.Stat()
		obj.Close()
		if err != nil || string(got) != want {
			t.Fatalf("%s: restored %d bytes, want %d (%v)", k, len(got), len(want), err)
		}
		if info.ContentType != "application/gzip" {
			t.Fatalf("%s: content type %q", k, info.ContentType)
		}
	}
	// Anything that isn't a backup archive is refused.
	if _, err := s.ReadTar(ctx, strings.NewReader("not a tar")); err == nil {
		t.Fatal("garbage must be refused")
	}
}

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/factoriato/guild-server/internal/config"
	"github.com/factoriato/guild-server/internal/objstore"
)

// objectsMain backs up or restores the crash and export buckets as a tar
// stream (deploy/compose/guild backup|restore):
//
//	lantern objects-backup  > objects.tar
//	lantern objects-restore < objects.tar
func objectsMain(cmd string) int {
	cfg := objstore.Config{Endpoint: config.String("GUILD_S3_ENDPOINT", "http://localhost:8333"), Region: config.String("GUILD_S3_REGION", "us-east-1")}
	var err error
	if cfg.AccessKey, err = config.Secret("GUILD_S3_ACCESS_KEY"); err == nil {
		cfg.SecretKey, err = config.Secret("GUILD_S3_SECRET_KEY")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	s, err := objstore.Open(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	var n int
	if cmd == "objects-backup" {
		n, err = s.WriteTar(ctx, os.Stdout, objstore.BackupBuckets...)
	} else {
		n, err = s.ReadTar(ctx, os.Stdin)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v (after %d objects)\n", cmd, err, n)
		return 1
	}
	fmt.Fprintf(os.Stderr, "%s: %d objects\n", cmd, n)
	return 0
}

// Package version holds build information stamped in with -ldflags.
package version

// Set at build time:
//
//	-ldflags "-X github.com/factoriato/guild-server/internal/version.Version=1.0.0 -X ...Commit=abc123"
var (
	Version = "dev"
	Commit  = "unknown"
)

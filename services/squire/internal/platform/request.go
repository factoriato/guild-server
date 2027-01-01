package platform

import (
	"context"
	"net/http"

	"github.com/factoriato/guild-server/internal/access"
)

func httpRequest(ctx context.Context) *http.Request { return access.Request(ctx) }

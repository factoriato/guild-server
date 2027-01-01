// Command relay runs the Co-op Sessions UDP relay (TECH_SPEC §11).
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/factoriato/guild-server/internal/config"
	"github.com/factoriato/guild-server/internal/health"
	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/services/relay/internal/api"
	"github.com/factoriato/guild-server/services/relay/internal/relay"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "probe" {
		os.Exit(probeMain(os.Args[2:]))
	}
	httpx.HealthcheckMain("http://127.0.0.1:8083/relay/healthz")
	log := httpx.Logger("relay")
	slog.SetDefault(log)
	if err := run(context.Background(), log); err != nil {
		log.Error("exit", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	internalToken, err := config.Secret("GUILD_INTERNAL_TOKEN")
	if err != nil {
		return err
	}
	squireURL := config.String("SQUIRE_INTERNAL_URL", "http://squire:8080")
	region := config.String("RELAY_REGION", "local")

	addr, err := net.ResolveUDPAddr("udp", config.String("RELAY_UDP_ADDR", ":7777"))
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	jwks := relay.NewJWKS(squireURL + "/squire/.well-known/jwks.json")
	srv := relay.New(conn, jwks.PublicKey, &relay.SquireSink{BaseURL: squireURL, Token: internalToken, Region: region, Log: log}, log)
	go func() {
		if err := srv.Serve(ctx); err != nil {
			log.Error("relay stopped", "error", err.Error())
		}
	}()
	log.Info("udp listening", "addr", conn.LocalAddr().String(), "region", region)

	h := &handlers{srv: srv, checks: []health.Check{
		{Name: "udp_socket", Run: func(context.Context) error {
			if conn.LocalAddr() == nil {
				return errors.New("udp socket closed")
			}
			return nil
		}},
	}}
	internalOnly := func(f api.StrictHandlerFunc, op string) api.StrictHandlerFunc {
		if op != "KickSlot" && op != "EndSession" {
			return f
		}
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Guild-Internal")), []byte(internalToken)) != 1 {
				return nil, httpx.ErrUnauthorized
			}
			return f(ctx, w, r, req)
		}
	}
	mux := http.NewServeMux()
	api.HandlerWithOptions(api.NewStrictHandlerWithOptions(h, []api.StrictMiddlewareFunc{internalOnly},
		api.StrictHTTPServerOptions{RequestErrorHandlerFunc: httpx.WriteRequestError, ResponseErrorHandlerFunc: httpx.WriteAPIError}),
		api.StdHTTPServerOptions{BaseRouter: mux, ErrorHandlerFunc: httpx.WriteRequestError})
	return httpx.Serve(ctx, log, httpx.NewServer(config.String("RELAY_HTTP_ADDR", ":8083"), mux))
}

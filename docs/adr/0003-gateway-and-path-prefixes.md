# 0003: One gateway and service path prefixes

Status: accepted, 1 Jan 2027.

## Context
The console uses httpOnly session cookies and CSRF checks, which are simplest with one origin. Game builds should need one endpoint setting, not one per product.

## Decision
- Every service mounts its routes under its own prefix: `/squire/…`, `/lantern/…`, `/crossroads/…`, `/relay/…`. The same paths work directly against a service or through the gateway.
- The console image (nginx) is also the gateway: it serves the SPA and proxies the prefixes to the services. It listens on port 8700 in Compose (8000 is often taken by local development servers).
- `/<service>/internal/…` routes are never proxied; they're for service-to-service calls on the private network.
- SDK settings have one `endpoint` (default `http://localhost:8700`).

## Consequences
- Managed hosting can replace nginx with any load balancer that routes by prefix.
- The relay's UDP port is separate; only its HTTP health goes through the gateway.

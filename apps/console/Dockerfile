# The console image is also the gateway (ADR 0003): nginx serves the SPA and
# routes /squire, /lantern, /crossroads and /relay to the services.
FROM node:22-alpine AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY . .
RUN npm run build

FROM nginx:1.30-alpine
COPY nginx.conf.template /etc/nginx/templates/default.conf.template
COPY --from=build /app/dist /usr/share/nginx/html
ENV SQUIRE_UPSTREAM=squire:8080 \
    LANTERN_UPSTREAM=lantern:8081 \
    CROSSROADS_UPSTREAM=crossroads:8082 \
    RELAY_UPSTREAM=relay:8083
EXPOSE 8700
HEALTHCHECK --interval=10s --timeout=4s --retries=6 CMD wget -q -O /dev/null http://127.0.0.1:8700/gateway/healthz || exit 1

ARG GO_IMAGE=golang:bookworm
FROM ${GO_IMAGE} AS server
WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN test "$(go env GOVERSION)" = "go$(awk '$1 == "go" {print $2}' go.mod)" && go mod download && go mod verify
COPY backend/cmd cmd
COPY backend/internal internal
COPY backend/migrations migrations
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /quizbot ./cmd/quizbot

FROM node:24.13.0-bookworm AS web
WORKDIR /web
COPY web/package*.json ./
RUN npm ci --no-audit --no-fund
COPY web/index.html web/vite.config.ts web/tsconfig.json ./
COPY web/src src
COPY backend/internal/telegram/covers /backend/internal/telegram/covers
RUN npm run build

# The same immutable image runs both services. Only the proxy gets the TLS key.
FROM nginx:stable-alpine@sha256:83cc137be6094da4a311e2882a048eb15d463ff06250f4c05dd611d27468bdce
COPY --from=server /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=server /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=server /quizbot /usr/local/bin/
COPY --from=web /web/dist /srv/quizzy
COPY infra/nginx.conf /etc/nginx/nginx.conf
ARG REVISION
LABEL org.opencontainers.image.revision=$REVISION
USER nginx
ENTRYPOINT ["quizbot"]
CMD ["serve"]

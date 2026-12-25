# Gateway image built from the repository root, for hosts that deploy the whole
# repo (Railway). Docker Compose uses services/gateway/Dockerfile.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY services/gateway/go.mod services/gateway/go.sum ./
RUN go mod download
COPY services/gateway/ .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/gateway ./cmd/console

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ /
EXPOSE 8080
CMD ["/gateway"]

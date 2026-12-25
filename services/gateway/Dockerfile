FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

FROM gcr.io/distroless/static-debian12:nonroot AS mockllm
COPY --from=build /out/mockllm /out/healthcheck /
ENTRYPOINT ["/mockllm"]

FROM gcr.io/distroless/static-debian12:nonroot AS console
COPY --from=build /out/console /out/healthcheck /
EXPOSE 8080
ENTRYPOINT ["/console"]

FROM gcr.io/distroless/static-debian12:nonroot AS gateway
COPY --from=build /out/gateway /out/healthcheck /
EXPOSE 8080
ENTRYPOINT ["/gateway"]

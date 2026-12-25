# Every Go program, built from the repository root. Railway builds the last
# stage; Docker Compose picks stages by name.
FROM python:3.12-slim AS models
WORKDIR /build
RUN pip install --no-cache-dir numpy==2.2.6 onnx==1.18.0
COPY services/gateway/models/fetch.py services/guard/narrow.py ./
RUN python fetch.py && python narrow.py out/judge.int8 out/judge.onnx && rm out/judge.int8

FROM golang:1.24-bookworm AS build
WORKDIR /src
COPY services/gateway/go.mod services/gateway/go.sum ./
RUN go mod download
COPY services/gateway/ .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/console ./cmd/mockllm ./cmd/healthcheck \
 && CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/gateway

FROM gcr.io/distroless/static-debian12:nonroot AS mockllm
COPY --from=build /out/mockllm /out/healthcheck /
ENTRYPOINT ["/mockllm"]

FROM gcr.io/distroless/static-debian12:nonroot AS console
COPY --from=build /out/console /out/healthcheck /
EXPOSE 8080
ENTRYPOINT ["/console"]

# glibc and libstdc++ are here for ONNX Runtime, which judges look-alike questions.
FROM gcr.io/distroless/cc-debian12:nonroot AS gateway
COPY --from=models /build/out /models
COPY --from=build /out/gateway /out/console /out/healthcheck /
# GOMEMLIMIT keeps the Go side near 200 MB; the models take about 200 MB more, and the smallest host has 512.
ENV CACHE_MODELS_DIR=/models MALLOC_ARENA_MAX=2 GOMEMLIMIT=200MiB
EXPOSE 8080
CMD ["/gateway"]

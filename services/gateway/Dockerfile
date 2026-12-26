# Every Go program and the platform's own models. Docker Compose picks stages by
# name. Railway builds the last one, which holds the gateway, the console and the
# models in one container, for a host with room for only that. The build needs
# nothing from outside this folder.
FROM python:3.12-slim AS files
WORKDIR /build
RUN pip install --no-cache-dir torch==2.16.0 --index-url https://download.pytorch.org/whl/cpu
RUN pip install --no-cache-dir transformers==5.27.1 onnx==1.18.0 onnxruntime==1.22.1 numpy==2.2.6 sentencepiece protobuf
COPY models/build.py models/narrow.py ./
RUN python build.py

FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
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
COPY --from=files /build/out/embed.* /build/out/judge.* /build/out/libonnxruntime.so /models/
COPY --from=build /out/gateway /out/console /out/healthcheck /
# GOMEMLIMIT keeps the Go side near 200 MB, as the smallest host has 512 in all.
ENV CACHE_MODELS_DIR=/models MALLOC_ARENA_MAX=2 GOMEMLIMIT=200MiB
EXPOSE 8080
CMD ["/gateway"]

FROM python:3.12-slim AS models
WORKDIR /app
COPY models/requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY models/serve.py .
COPY --from=files /build/out/kavach.* /build/out/nandi.* files/
ENV MALLOC_ARENA_MAX=2 PYTHONDONTWRITEBYTECODE=1
USER nobody
EXPOSE 8082
CMD ["python", "serve.py"]

FROM models AS together
COPY --from=files /build/out/embed.* /build/out/judge.* /build/out/libonnxruntime.so /models/
COPY --from=build /out/gateway /out/console /out/healthcheck /
ENV CACHE_MODELS_DIR=/models GOMEMLIMIT=160MiB MODELS_COMMAND="python /app/serve.py"
EXPOSE 8080
CMD ["/gateway"]

# Builds glasshouse into one minimal image: the Rust storage engine and the
# Go API server, both built from source, run together by docker/entrypoint.sh
# so the container looks like one database from the outside (`docker run`
# exposes only the API port; the storage server is internal-only).
#
# Build from the REPO ROOT (needs both storage/ and proto/):
#   docker build -f docker/Dockerfile -t glasshouse .

FROM rust:1.90-slim AS rust-builder
RUN apt-get update \
    && apt-get install -y --no-install-recommends protobuf-compiler \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY proto/ proto/
COPY storage/ storage/
RUN cd storage && cargo build --release --bin grpc_server

FROM golang:1.27 AS go-builder
WORKDIR /src
COPY server/ server/
RUN cd server && CGO_ENABLED=0 go build -o /out/apiserver ./cmd/apiserver

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=rust-builder /src/storage/target/release/grpc_server /usr/local/bin/grpc_server
COPY --from=go-builder /out/apiserver /usr/local/bin/apiserver
COPY docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh

VOLUME ["/var/lib/glasshouse"]
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]

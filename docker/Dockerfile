# Builds glasshouse into one minimal image. The Go API server talks to the
# Rust storage engine in-process via cgo/FFI (server/ffistore) rather than
# over gRPC to a second binary — see docs/architecture.md's "Go <-> Rust:
# two paths, not one" and benchmarks/db-benchmark.md, which found the gRPC
# round trip was the dominant cost in every workload. One container, one
# process, no internal network hop. (The gRPC storage server is still built
# here too, for docker-compose.yml's optional multi-process stack and for
# anyone running a remote storage server directly — but this image's own
# entrypoint no longer starts a second process.)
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
RUN cd storage && cargo build --release --bin grpc_server && cargo build --release --lib

FROM golang:1.27 AS go-builder
RUN apt-get update \
    && apt-get install -y --no-install-recommends gcc libc6-dev \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY storage/include/ storage/include/
COPY --from=rust-builder /src/storage/target/release/libstorage.so storage/target/release/libstorage.so
COPY server/ server/
RUN cd server && CGO_ENABLED=1 go build -o /out/apiserver ./cmd/apiserver

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=rust-builder /src/storage/target/release/grpc_server /usr/local/bin/grpc_server
COPY --from=rust-builder /src/storage/target/release/libstorage.so /usr/local/lib/libstorage.so
COPY --from=go-builder /out/apiserver /usr/local/bin/apiserver
COPY docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh \
    && ldconfig

VOLUME ["/var/lib/glasshouse"]
EXPOSE 8080
ENV LD_LIBRARY_PATH=/usr/local/lib
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]

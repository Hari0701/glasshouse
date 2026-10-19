# storagev1 — generated, do not hand-edit

Generated from `../../proto/storage.proto`, the single source of truth for
this contract (see that file's own comments, and `docs/architecture.md`'s
"Contracts between components" rule — defined once, generated into every
language, so the two sides can't silently drift apart).

Regenerate with:

```bash
protoc --go_out=server --go_opt=paths=source_relative \
  --go-grpc_out=server --go-grpc_opt=paths=source_relative \
  --proto_path=proto storage.proto
# then: mv server/storage*.pb.go server/storagev1/
```

(run from the repo root; needs `protoc`, `protoc-gen-go`, and
`protoc-gen-go-grpc` on `PATH`)

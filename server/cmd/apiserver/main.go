// apiserver is the process the dashboard talks to. It serves the HTTP query
// API (httpapi) on top of the real sql.Engine, backed by one of two
// interchangeable sql.Store implementations:
//
//   - gRPC (default): dials a separately-running glasshouse storage server
//     (storage/src/bin/grpc_server.rs) over the network. The right choice
//     when the storage engine is remote or shared by multiple API servers.
//   - in-process (-store ffi): calls directly into the Rust storage engine
//     via cgo (server/ffistore), in this same process. No network hop, no
//     second binary — see docs/architecture.md's "Go <-> Rust: two paths,
//     not one". This is what docker/Dockerfile now builds by default, since
//     a single container has no reason to pay the gRPC cost between its own
//     two halves.
package main

import (
	"flag"
	"log"
	"net/http"

	"glasshouse/server"
	"glasshouse/server/ffistore"
	"glasshouse/server/httpapi"
	"glasshouse/server/sql"
)

func main() {
	storeKind := flag.String("store", "grpc", "storage backend: \"grpc\" (dial a running storage server) or \"ffi\" (in-process, cgo)")
	storageAddr := flag.String("storage", "127.0.0.1:50051", "address of the running glasshouse storage gRPC server (store=grpc only)")
	walPath := flag.String("wal", "data.wal", "path to the WAL file (store=ffi only)")
	bufferPoolPages := flag.Int("buffer-pool-pages", 1024, "buffer pool capacity in pages (store=ffi only)")
	catalogPath := flag.String("catalog", "catalog.json", "path to the SQL catalog sidecar file")
	httpAddr := flag.String("http", "127.0.0.1:8080", "address to serve the HTTP query API on")
	flag.Parse()

	var store sql.Store
	switch *storeKind {
	case "grpc":
		client, err := server.Dial(*storageAddr)
		if err != nil {
			log.Fatalf("dialing storage server at %s: %v", *storageAddr, err)
		}
		defer client.Close()
		store = client
		log.Printf("glasshouse apiserver: storage backend is gRPC at %s", *storageAddr)
	case "ffi":
		fstore, err := ffistore.Open(*walPath, *bufferPoolPages)
		if err != nil {
			log.Fatalf("opening in-process storage (wal=%s): %v", *walPath, err)
		}
		defer fstore.Close()
		store = fstore
		log.Printf("glasshouse apiserver: storage backend is in-process (ffi), wal=%s", *walPath)
	default:
		log.Fatalf("unknown -store %q: want \"grpc\" or \"ffi\"", *storeKind)
	}

	catalog, err := sql.OpenCatalog(*catalogPath)
	if err != nil {
		log.Fatalf("opening catalog at %s: %v", *catalogPath, err)
	}

	engine := sql.NewEngine(catalog, store)
	api := &httpapi.Server{Engine: engine}

	log.Printf("glasshouse apiserver listening on http://%s (catalog: %s)", *httpAddr, *catalogPath)
	if err := http.ListenAndServe(*httpAddr, api.Handler()); err != nil {
		log.Fatal(err)
	}
}

// apiserver is the process the dashboard talks to: it dials a running
// glasshouse storage gRPC server (storage/src/bin/grpc_server.rs) and serves
// the HTTP query API (httpapi) on top of the real sql.Engine. It does not
// embed or fake the storage layer — same real Insert/Get/Range path as
// client_test.go and the SQLite comparison test.
package main

import (
	"flag"
	"log"
	"net/http"

	"glasshouse/server"
	"glasshouse/server/httpapi"
	"glasshouse/server/sql"
)

func main() {
	storageAddr := flag.String("storage", "127.0.0.1:50051", "address of the running glasshouse storage gRPC server")
	catalogPath := flag.String("catalog", "catalog.json", "path to the SQL catalog sidecar file")
	httpAddr := flag.String("http", "127.0.0.1:8080", "address to serve the HTTP query API on")
	flag.Parse()

	client, err := server.Dial(*storageAddr)
	if err != nil {
		log.Fatalf("dialing storage server at %s: %v", *storageAddr, err)
	}
	defer client.Close()

	catalog, err := sql.OpenCatalog(*catalogPath)
	if err != nil {
		log.Fatalf("opening catalog at %s: %v", *catalogPath, err)
	}

	engine := sql.NewEngine(catalog, client)
	api := &httpapi.Server{Engine: engine}

	log.Printf("glasshouse apiserver listening on http://%s (storage backend: %s, catalog: %s)", *httpAddr, *storageAddr, *catalogPath)
	if err := http.ListenAndServe(*httpAddr, api.Handler()); err != nil {
		log.Fatal(err)
	}
}

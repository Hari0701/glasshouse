// Package server is the Go side of the Storage API contract: a client of the
// Rust gRPC server in storage/src/bin/grpc_server.rs. Per docs/architecture.md,
// Go is the SQL/server layer that calls down into Rust's storage over gRPC —
// this package is that call-down, not yet the SQL layer itself (that's v0.3).
package server

import (
	"context"
	"fmt"

	"glasshouse/server/sql"
	storagev1 "glasshouse/server/storagev1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const ValueSize = 256 // must match storage/src/page.rs's VALUE_SIZE

// Client is a thin, typed wrapper around the generated gRPC stub.
type Client struct {
	conn *grpc.ClientConn
	api  storagev1.StorageClient
}

// Dial connects to a running glasshouse storage gRPC server at addr
// (e.g. "127.0.0.1:50051").
func Dial(addr string) (*Client, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, api: storagev1.NewStorageClient(conn)}, nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}

// Insert inserts or overwrites key with value. value must be exactly
// ValueSize bytes (the server enforces this too; this check just fails
// fast with a clearer message).
func (c *Client) Insert(ctx context.Context, key uint64, value []byte) error {
	if len(value) != ValueSize {
		return fmt.Errorf("value must be exactly %d bytes, got %d", ValueSize, len(value))
	}
	_, err := c.api.Insert(ctx, &storagev1.InsertRequest{Key: key, Value: value})
	return err
}

// Get looks up key. found=false means the key does not exist (not an error).
func (c *Client) Get(ctx context.Context, key uint64) (value []byte, found bool, err error) {
	resp, err := c.api.Get(ctx, &storagev1.GetRequest{Key: key})
	if err != nil {
		return nil, false, err
	}
	return resp.Value, resp.Found, nil
}

// Entry is one key/value pair from a Range call — a plain alias to sql.Entry
// so *Client satisfies sql.Store with exactly one shared type, not two
// structurally-identical-but-distinct ones.
type Entry = sql.Entry

// Range performs an inclusive range scan [startKey, endKey] in ascending
// key order.
func (c *Client) Range(ctx context.Context, startKey, endKey uint64) ([]Entry, error) {
	resp, err := c.api.Range(ctx, &storagev1.RangeRequest{StartKey: startKey, EndKey: endKey})
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(resp.Entries))
	for i, e := range resp.Entries {
		out[i] = Entry{Key: e.Key, Value: e.Value}
	}
	return out, nil
}

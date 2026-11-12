// Package httpapi is the Dashboard API from docs/architecture.md: "HTTP for
// queries". It is a thin JSON wrapper around sql.Engine — no SQL or planning
// logic lives here, only request/response plumbing — so the dashboard and
// any other HTTP caller exercise exactly the same engine the Go tests do.
package httpapi

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"glasshouse/server/sql"
)

// Value is the wire form of sql.Value: one of IntValue/StrValue is set,
// mirroring Value.IsInt. Exported field names chosen for a clean JSON
// dashboard-side type, not reused from sql.Value directly.
type Value struct {
	IsInt    bool   `json:"isInt"`
	IntValue int64  `json:"intValue,omitempty"`
	StrValue string `json:"strValue,omitempty"`
}

func fromSQLValue(v sql.Value) Value {
	return Value{IsInt: v.IsInt, IntValue: v.Int, StrValue: v.Str}
}

// QueryRequest is the POST /api/query body.
type QueryRequest struct {
	SQL string `json:"sql"`
}

// QueryResponse mirrors sql.QueryResult, JSON-friendly. Error is set (and
// everything else omitted) when Execute returned an error — the dashboard
// always gets a 200 with a structured body, since a SQL error is normal
// query-editor feedback, not a server fault.
type QueryResponse struct {
	Error        string    `json:"error,omitempty"`
	Message      string    `json:"message,omitempty"`
	Columns      []string  `json:"columns,omitempty"`
	Rows         [][]Value `json:"rows,omitempty"`
	TraceSteps   []string  `json:"traceSteps,omitempty"`
	RowsExamined int       `json:"rowsExamined,omitempty"`
	RowsReturned int       `json:"rowsReturned,omitempty"`
}

// Server holds the one real sql.Engine every request is executed against.
type Server struct {
	Engine *sql.Engine
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/query", s.handleQuery)
	mux.HandleFunc("/api/health", s.handleHealth)
	return withCORS(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (s *Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req QueryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, QueryResponse{Error: "invalid request body: " + err.Error()})
		return
	}

	res, err := s.Engine.Execute(context.Background(), req.SQL)
	if err != nil {
		writeJSON(w, QueryResponse{Error: err.Error()})
		return
	}

	resp := QueryResponse{Message: res.Message, Columns: res.Columns}
	if res.Rows != nil {
		resp.Rows = make([][]Value, len(res.Rows))
		for i, row := range res.Rows {
			out := make([]Value, len(row))
			for j, v := range row {
				out[j] = fromSQLValue(v)
			}
			resp.Rows[i] = out
		}
	}
	if res.Trace != nil {
		resp.TraceSteps = res.Trace.Steps
		resp.RowsExamined = res.Trace.RowsExamined
		resp.RowsReturned = res.Trace.RowsReturned
	}
	writeJSON(w, resp)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("httpapi: failed writing response: %v", err)
	}
}

// withCORS allows the Next.js dev server (a different origin in local dev)
// to call this API directly, with no separate proxy config needed.
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

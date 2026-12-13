"use client";

import { useState } from "react";

// Wire-format mirror of httpapi.QueryResponse (server/httpapi/httpapi.go).
// Kept as a hand-written type, not generated, since v0.3's scope is one
// small handler — codegen would be overhead, not safety, at this size.
type Value = { isInt: boolean; intValue?: number; strValue?: string };
type QueryResponse = {
  error?: string;
  message?: string;
  columns?: string[];
  rows?: Value[][];
  traceSteps?: string[];
  rowsExamined?: number;
  rowsReturned?: number;
};

const API_URL = process.env.NEXT_PUBLIC_API_URL ?? "http://127.0.0.1:8080";

const EXAMPLES = [
  "CREATE DATABASE shop",
  "USE shop",
  "CREATE TABLE users (id INTEGER, name TEXT)",
  "INSERT INTO users VALUES (1, 'alice')",
  "SELECT * FROM users WHERE id = 1",
  "SELECT * FROM users",
  "CREATE TABLE audit_log (id INTEGER, name TEXT)",
  "CREATE TRIGGER log_insert AFTER INSERT ON users INSERT INTO audit_log VALUES (NEW.id, NEW.name)",
  "SHOW VERSION",
  "SELECT * FROM users AS OF VERSION 1",
  "BEGIN",
  "INSERT INTO users VALUES (3, 'carol')",
  "COMMIT",
  "ROLLBACK",
];

function formatValue(v: Value): string {
  return v.isInt ? String(v.intValue ?? 0) : v.strValue ?? "";
}

export default function Page() {
  const [sql, setSQL] = useState(EXAMPLES[0]);
  const [result, setResult] = useState<QueryResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [history, setHistory] = useState<{ sql: string; ok: boolean }[]>([]);

  async function run() {
    setLoading(true);
    try {
      const res = await fetch(`${API_URL}/api/query`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ sql }),
      });
      const body: QueryResponse = await res.json();
      setResult(body);
      setHistory((h) => [{ sql, ok: !body.error }, ...h].slice(0, 20));
    } catch (e) {
      setResult({ error: `could not reach GlasshouseDB API at ${API_URL}: ${String(e)}` });
    } finally {
      setLoading(false);
    }
  }

  return (
    <main style={{ maxWidth: 900, margin: "0 auto", padding: "32px 24px" }}>
      <h1 style={{ fontSize: 20, marginBottom: 4 }}>GlasshouseDB</h1>
      <p style={{ color: "#888", marginTop: 0, marginBottom: 24, fontSize: 13 }}>
        Raw SQL editor and explain-trace viewer. Every SELECT below explains how it was executed
        — point lookup by primary key, or a full table scan — because that is the whole point
        of the trace: nothing runs invisibly.
      </p>

      <textarea
        value={sql}
        onChange={(e) => setSQL(e.target.value)}
        onKeyDown={(e) => {
          if ((e.metaKey || e.ctrlKey) && e.key === "Enter") run();
        }}
        rows={4}
        spellCheck={false}
        style={{
          width: "100%",
          boxSizing: "border-box",
          background: "#12151c",
          color: "#e6e6e6",
          border: "1px solid #2a2f3a",
          borderRadius: 6,
          padding: 12,
          fontSize: 14,
          fontFamily: "inherit",
          resize: "vertical",
        }}
      />

      <div style={{ display: "flex", gap: 8, marginTop: 12, alignItems: "center" }}>
        <button
          onClick={run}
          disabled={loading}
          style={{
            background: "#3b82f6",
            color: "white",
            border: "none",
            borderRadius: 6,
            padding: "8px 16px",
            fontSize: 14,
            cursor: loading ? "default" : "pointer",
            opacity: loading ? 0.6 : 1,
          }}
        >
          {loading ? "Running…" : "Run (⌘⏎)"}
        </button>
        <span style={{ color: "#666", fontSize: 12 }}>examples:</span>
        {EXAMPLES.map((ex) => (
          <button
            key={ex}
            onClick={() => setSQL(ex)}
            style={{
              background: "transparent",
              color: "#8ab4f8",
              border: "1px solid #2a2f3a",
              borderRadius: 4,
              padding: "4px 8px",
              fontSize: 11,
              cursor: "pointer",
            }}
          >
            {ex.split(" ").slice(0, 2).join(" ")}
          </button>
        ))}
      </div>

      {result?.error && (
        <div
          style={{
            marginTop: 20,
            background: "#2a1418",
            border: "1px solid #5c2a32",
            color: "#f28b94",
            borderRadius: 6,
            padding: 12,
            fontSize: 13,
          }}
        >
          {result.error}
        </div>
      )}

      {result?.message && !result.error && (
        <div style={{ marginTop: 20, color: "#8fd19e", fontSize: 13 }}>{result.message}</div>
      )}

      {result?.columns && (
        <div style={{ marginTop: 20 }}>
          <table style={{ width: "100%", borderCollapse: "collapse", fontSize: 13 }}>
            <thead>
              <tr>
                {result.columns.map((c) => (
                  <th
                    key={c}
                    style={{
                      textAlign: "left",
                      borderBottom: "1px solid #2a2f3a",
                      padding: "6px 8px",
                      color: "#888",
                      fontWeight: 400,
                    }}
                  >
                    {c}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {(result.rows ?? []).map((row, i) => (
                <tr key={i}>
                  {row.map((v, j) => (
                    <td key={j} style={{ borderBottom: "1px solid #1a1d24", padding: "6px 8px" }}>
                      {formatValue(v)}
                    </td>
                  ))}
                </tr>
              ))}
              {(result.rows ?? []).length === 0 && (
                <tr>
                  <td colSpan={result.columns.length} style={{ padding: "6px 8px", color: "#666" }}>
                    (no rows)
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
      )}

      {result?.traceSteps && (
        <div
          style={{
            marginTop: 20,
            background: "#12151c",
            border: "1px solid #2a2f3a",
            borderRadius: 6,
            padding: 12,
          }}
        >
          <div style={{ fontSize: 11, color: "#888", marginBottom: 8, textTransform: "uppercase" }}>
            explain trace — {result.rowsExamined} row(s) examined, {result.rowsReturned} returned
          </div>
          <ol style={{ margin: 0, paddingLeft: 18, fontSize: 13, color: "#cfd3da" }}>
            {result.traceSteps.map((s, i) => (
              <li key={i} style={{ marginBottom: 4 }}>
                {s}
              </li>
            ))}
          </ol>
        </div>
      )}

      {history.length > 0 && (
        <div style={{ marginTop: 32 }}>
          <div style={{ fontSize: 11, color: "#888", marginBottom: 8, textTransform: "uppercase" }}>
            history
          </div>
          <ul style={{ listStyle: "none", margin: 0, padding: 0, fontSize: 12 }}>
            {history.map((h, i) => (
              <li
                key={i}
                onClick={() => setSQL(h.sql)}
                style={{
                  cursor: "pointer",
                  padding: "4px 0",
                  color: h.ok ? "#8fd19e" : "#f28b94",
                  borderBottom: "1px solid #1a1d24",
                }}
              >
                {h.ok ? "✓" : "✗"} {h.sql}
              </li>
            ))}
          </ul>
        </div>
      )}
    </main>
  );
}

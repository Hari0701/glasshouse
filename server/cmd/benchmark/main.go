// benchmark is v0.5's exit criterion: "public benchmarks against SQLite and
// PostgreSQL on defined workloads... results, charts and limitations
// documented." It runs the same four defined workloads against glasshouse
// (the real Rust storage server + real gRPC + the real Go SQL engine, the
// same path every other test in this repo uses — not a shortcut), SQLite
// (modernc.org/sqlite, pure Go, no cgo), and PostgreSQL (via pgx), and
// writes a markdown report with real numbers to benchmarks/db-benchmark.md.
//
// Run with: go run ./cmd/benchmark [-pg-dsn <dsn>]
// (from server/; needs cargo and the storage crate to build the real
// server, and a reachable PostgreSQL — see benchmarks/README.md for how
// this was run, including the throwaway instance used to produce the
// published numbers).
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	glasshouseserver "glasshouse/server"
	"glasshouse/server/ffistore"
	glasshousesql "glasshouse/server/sql"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Defined workloads, stated plainly so the numbers mean something specific:
const (
	autocommitInsertCount = 500  // individually-committed inserts: every write durably confirmed on its own
	batchInsertCount      = 5000 // one transaction, batchInsertCount inserts, one commit
	pointLookupCount      = 500  // random point lookups by primary key, after the batch insert
	scanCategoryCount     = 20   // distinct `category` values for the filtered-scan workload
	scanTableRowCount     = 5000 // rows loaded before the filtered-scan workload runs
)

// Target is the common interface every system under test implements, so the
// workload functions below are written once and run against all three.
type Target interface {
	Name() string
	CreateTable(ctx context.Context, table string) error
	Insert(ctx context.Context, table string, id int64, category string) error
	BeginTxn(ctx context.Context) error
	CommitTxn(ctx context.Context) error
	PointLookup(ctx context.Context, table string, id int64) (found bool, err error)
	ScanFilter(ctx context.Context, table string, category string) (count int, err error)
	Close() error
}

type workloadResult struct {
	name      string
	ops       int
	elapsed   time.Duration
	opsPerSec float64
	note      string
}

func timeIt(ops int, name, note string, fn func()) workloadResult {
	start := time.Now()
	fn()
	elapsed := time.Since(start)
	return workloadResult{
		name:      name,
		ops:       ops,
		elapsed:   elapsed,
		opsPerSec: float64(ops) / elapsed.Seconds(),
		note:      note,
	}
}

func runWorkloads(ctx context.Context, t Target) ([]workloadResult, error) {
	var results []workloadResult

	// Workload A: autocommit inserts — every write its own durably
	// confirmed operation (no batching), the worst case for fsync-bound
	// systems and the most common case for a naive client.
	if err := t.CreateTable(ctx, "autocommit_tbl"); err != nil {
		return nil, fmt.Errorf("%s: create autocommit_tbl: %w", t.Name(), err)
	}
	results = append(results, timeIt(autocommitInsertCount, "autocommit insert", fmt.Sprintf("%d individually-committed inserts", autocommitInsertCount), func() {
		for i := 0; i < autocommitInsertCount; i++ {
			if err := t.Insert(ctx, "autocommit_tbl", int64(i), fmt.Sprintf("cat_%d", i%scanCategoryCount)); err != nil {
				log.Fatalf("%s: autocommit insert %d: %v", t.Name(), i, err)
			}
		}
	}))

	// Workload B: one transaction, batchInsertCount inserts, one commit —
	// the point of batching: amortize the durability cost over many rows.
	if err := t.CreateTable(ctx, "batch_tbl"); err != nil {
		return nil, fmt.Errorf("%s: create batch_tbl: %w", t.Name(), err)
	}
	results = append(results, timeIt(batchInsertCount, "batched transaction insert", fmt.Sprintf("%d inserts, one BEGIN/COMMIT", batchInsertCount), func() {
		if err := t.BeginTxn(ctx); err != nil {
			log.Fatalf("%s: BEGIN: %v", t.Name(), err)
		}
		for i := 0; i < batchInsertCount; i++ {
			if err := t.Insert(ctx, "batch_tbl", int64(i), fmt.Sprintf("cat_%d", i%scanCategoryCount)); err != nil {
				log.Fatalf("%s: batch insert %d: %v", t.Name(), i, err)
			}
		}
		if err := t.CommitTxn(ctx); err != nil {
			log.Fatalf("%s: COMMIT: %v", t.Name(), err)
		}
	}))

	// Workload C: random point lookups by primary key, against the table
	// Workload B just populated.
	rng := rand.New(rand.NewSource(42))
	ids := make([]int64, pointLookupCount)
	for i := range ids {
		ids[i] = int64(rng.Intn(batchInsertCount))
	}
	foundCount := 0
	results = append(results, timeIt(pointLookupCount, "point lookup by primary key", fmt.Sprintf("%d random lookups into the %d-row batch table", pointLookupCount, batchInsertCount), func() {
		for _, id := range ids {
			found, err := t.PointLookup(ctx, "batch_tbl", id)
			if err != nil {
				log.Fatalf("%s: point lookup %d: %v", t.Name(), id, err)
			}
			if found {
				foundCount++
			}
		}
	}))
	if foundCount != pointLookupCount {
		return nil, fmt.Errorf("%s: expected all %d point lookups to find a row, got %d", t.Name(), pointLookupCount, foundCount)
	}

	// Workload D: a filtered full-table scan (WHERE category = ... on a
	// non-indexed column) over a freshly-loaded table.
	if err := t.CreateTable(ctx, "scan_tbl"); err != nil {
		return nil, fmt.Errorf("%s: create scan_tbl: %w", t.Name(), err)
	}
	if err := t.BeginTxn(ctx); err != nil {
		return nil, fmt.Errorf("%s: BEGIN for scan load: %w", t.Name(), err)
	}
	for i := 0; i < scanTableRowCount; i++ {
		if err := t.Insert(ctx, "scan_tbl", int64(i), fmt.Sprintf("cat_%d", i%scanCategoryCount)); err != nil {
			return nil, fmt.Errorf("%s: scan table load %d: %w", t.Name(), i, err)
		}
	}
	if err := t.CommitTxn(ctx); err != nil {
		return nil, fmt.Errorf("%s: COMMIT for scan load: %w", t.Name(), err)
	}
	var matched int
	results = append(results, timeIt(scanTableRowCount, "filtered full scan", fmt.Sprintf("WHERE category = 'cat_0' over %d rows (no index on category)", scanTableRowCount), func() {
		var err error
		matched, err = t.ScanFilter(ctx, "scan_tbl", "cat_0")
		if err != nil {
			log.Fatalf("%s: scan: %v", t.Name(), err)
		}
	}))
	expectedMatched := scanTableRowCount / scanCategoryCount
	if matched != expectedMatched {
		return nil, fmt.Errorf("%s: expected %d rows matching cat_0, got %d", t.Name(), expectedMatched, matched)
	}

	return results, nil
}

// namedResults pairs a system's display name with its workload results —
// generic over however many systems main() decides to run, so adding the
// in-process FFI target didn't need every downstream function rewritten.
type namedResults struct {
	name    string
	results []workloadResult
}

func main() {
	pgDSN := flag.String("pg-dsn", "postgres://bench@127.0.0.1:5544/postgres?sslmode=disable", "PostgreSQL connection string")
	flag.Parse()

	ctx := context.Background()
	var all []namedResults

	fmt.Println("=== glasshouse (gRPC) ===")
	gh, ghCleanup, err := newGlasshouseTarget(ctx)
	if err != nil {
		log.Fatalf("setting up glasshouse (gRPC) target: %v", err)
	}
	defer ghCleanup()
	ghResults, err := runWorkloads(ctx, gh)
	if err != nil {
		log.Fatalf("glasshouse (gRPC) workloads: %v", err)
	}
	all = append(all, namedResults{"glasshouse (gRPC)", ghResults})

	fmt.Println("=== glasshouse (in-process FFI) ===")
	ghFFI, ghFFICleanup, err := newGlasshouseFFITarget(ctx)
	if err != nil {
		log.Fatalf("setting up glasshouse (in-process) target: %v", err)
	}
	defer ghFFICleanup()
	ghFFIResults, err := runWorkloads(ctx, ghFFI)
	if err != nil {
		log.Fatalf("glasshouse (in-process) workloads: %v", err)
	}
	all = append(all, namedResults{"glasshouse (in-process)", ghFFIResults})

	fmt.Println("=== SQLite ===")
	sq, err := newSQLiteTarget()
	if err != nil {
		log.Fatalf("setting up SQLite target: %v", err)
	}
	defer sq.Close()
	sqResults, err := runWorkloads(ctx, sq)
	if err != nil {
		log.Fatalf("SQLite workloads: %v", err)
	}
	all = append(all, namedResults{"SQLite", sqResults})

	fmt.Println("=== PostgreSQL ===")
	pg, err := newPostgresTarget(*pgDSN)
	if err != nil {
		log.Fatalf("setting up PostgreSQL target (is it running? see benchmarks/README.md): %v", err)
	}
	defer pg.Close()
	pgResults, err := runWorkloads(ctx, pg)
	if err != nil {
		log.Fatalf("PostgreSQL workloads: %v", err)
	}
	all = append(all, namedResults{"PostgreSQL", pgResults})

	report := buildReport(all)
	fmt.Println(report)

	repoRoot, _ := filepath.Abs("..")
	outPath := filepath.Join(repoRoot, "benchmarks", "db-benchmark.md")
	if err := os.WriteFile(outPath, []byte(report), 0o644); err != nil {
		log.Fatalf("writing report: %v", err)
	}
	fmt.Println("Written to", outPath)

	chart := buildChartSVG(all)
	chartPath := filepath.Join(repoRoot, "benchmarks", "db-benchmark-chart.svg")
	if err := os.WriteFile(chartPath, []byte(chart), 0o644); err != nil {
		log.Fatalf("writing chart: %v", err)
	}
	fmt.Println("Written to", chartPath)
}

var chartColors = []string{"1E2761", "50808E", "97BC62", "CADCFC", "B85042"}

// buildChartSVG draws one horizontal log-scale bar group per workload (the
// systems' ops/sec span several orders of magnitude, so a linear scale
// would make every glasshouse bar invisible next to SQLite's).
func buildChartSVG(all []namedResults) string {
	const width, barHeight, leftLabel, chartW = 820, 20, 230, 520
	rowHeight := len(all)*(barHeight+4) + 20
	workloadCount := len(all[0].results)
	height := workloadCount*rowHeight + 40

	maxVal := 1.0
	for _, nr := range all {
		for _, r := range nr.results {
			if r.opsPerSec > maxVal {
				maxVal = r.opsPerSec
			}
		}
	}
	logMax := math.Log10(maxVal)

	barWidth := func(v float64) float64 {
		if v <= 1 {
			return 2
		}
		return (math.Log10(v) / logMax) * chartW
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf(
		`<svg viewBox="0 0 %d %d" xmlns="http://www.w3.org/2000/svg" font-family="ui-monospace, Menlo, monospace">`+"\n",
		width, height,
	))
	b.WriteString(`<rect width="100%" height="100%" fill="#0b0d12"/>` + "\n")
	b.WriteString(`<text x="20" y="24" fill="#e6e6e6" font-size="15">ops/sec per workload, per system (log scale)</text>` + "\n")

	y := 50
	for i := 0; i < workloadCount; i++ {
		b.WriteString(fmt.Sprintf(`<text x="20" y="%d" fill="#cfd3da" font-size="12">%s</text>`+"\n", y+barHeight, all[0].results[i].name))
		for j, nr := range all {
			v := nr.results[i].opsPerSec
			by := y + j*(barHeight+4)
			w := barWidth(v)
			color := chartColors[j%len(chartColors)]
			b.WriteString(fmt.Sprintf(
				`<rect x="%d" y="%d" width="%.1f" height="%d" fill="#%s"/>`+"\n",
				leftLabel, by, w, barHeight, color,
			))
			b.WriteString(fmt.Sprintf(
				`<text x="%d" y="%d" fill="#e6e6e6" font-size="11">%s: %.0f/s</text>`+"\n",
				leftLabel+int(w)+8, by+barHeight-6, nr.name, v,
			))
		}
		y += rowHeight
	}
	b.WriteString("</svg>\n")
	return b.String()
}

func buildReport(all []namedResults) string {
	var b strings.Builder
	b.WriteString("# glasshouse vs SQLite vs PostgreSQL — v0.5/v0.6 performance work\n\n")
	b.WriteString(fmt.Sprintf(
		"Run on %s. **glasshouse (gRPC)**: the real Rust storage server + real gRPC + the real Go SQL "+
			"engine, talking over a network socket — the original v0.5 architecture. **glasshouse "+
			"(in-process)**: the SAME Go SQL engine, but calling directly into the same Rust storage "+
			"engine via cgo (`server/ffistore`) — no gRPC, no TCP, no serialization, no second process; "+
			"added specifically because the original benchmark found the gRPC round trip was the "+
			"dominant cost in every workload. SQLite: `modernc.org/sqlite` (pure Go, no cgo), a real "+
			"on-disk file. PostgreSQL: a real local `postgres` 14 instance over a Unix socket. Reproduce "+
			"with `go run ./server/cmd/benchmark` — see `benchmarks/README.md` for exact setup.\n\n",
		time.Now().Format("2006-01-02"),
	))

	b.WriteString("## Results\n\n")
	b.WriteString("![benchmark chart](db-benchmark-chart.svg)\n\n")
	b.WriteString("| Workload |")
	for _, nr := range all {
		b.WriteString(fmt.Sprintf(" %s |", nr.name))
	}
	b.WriteString(" Fastest |\n|---|")
	for range all {
		b.WriteString("---|")
	}
	b.WriteString("---|\n")

	for i := range all[0].results {
		b.WriteString(fmt.Sprintf("| %s |", all[0].results[i].name))
		fastestName := all[0].name
		fastestVal := all[0].results[i].opsPerSec
		for _, nr := range all {
			v := nr.results[i].opsPerSec
			b.WriteString(fmt.Sprintf(" %.0f ops/sec |", v))
			if v > fastestVal {
				fastestVal = v
				fastestName = nr.name
			}
		}
		b.WriteString(fmt.Sprintf(" %s |\n", fastestName))
	}

	b.WriteString("\n## What each workload actually did\n\n")
	for _, r := range all[0].results {
		b.WriteString(fmt.Sprintf("- **%s**: %s\n", r.name, r.note))
	}

	// How much the in-process fix actually closed the gap, per workload —
	// the whole point of adding it, so it gets its own section rather than
	// being left for the reader to compute from the table.
	b.WriteString("\n## How much the in-process fix actually helped\n\n")
	b.WriteString("| Workload | gRPC | in-process | speedup |\n|---|---|---|---|\n")
	var grpcResults, ffiResults []workloadResult
	for _, nr := range all {
		if nr.name == "glasshouse (gRPC)" {
			grpcResults = nr.results
		}
		if nr.name == "glasshouse (in-process)" {
			ffiResults = nr.results
		}
	}
	if grpcResults != nil && ffiResults != nil {
		for i := range grpcResults {
			speedup := ffiResults[i].opsPerSec / grpcResults[i].opsPerSec
			b.WriteString(fmt.Sprintf(
				"| %s | %.0f ops/sec | %.0f ops/sec | %.1fx |\n",
				grpcResults[i].name, grpcResults[i].opsPerSec, ffiResults[i].opsPerSec, speedup,
			))
		}
	}

	b.WriteString("\n## Limitations, stated honestly\n\n")
	b.WriteString(
		"- **The in-process mode isn't the deployed architecture.** It requires cgo and linking directly " +
			"against the Rust library in the same process — real for local/embedded use, but the real " +
			"client-server deployment (a remote storage server, multiple client processes) still needs " +
			"gRPC. Both paths are kept; this isn't a replacement, it's an additional mode for when the " +
			"network hop isn't actually needed.\n" +
			"- **Every autocommit insert still does two storage calls, not one** (a `Get` to check for a " +
			"duplicate primary key, then the `Insert`) — a real correctness feature (the SQLite-comparison " +
			"test in v0.3 caught a bug here), unaffected by the gRPC-vs-in-process choice since both calls " +
			"now cost much less, but the two-calls-per-insert shape is unchanged.\n" +
			"- **No query planner cost-based optimization, still no secondary indexes.** The filtered-scan " +
			"workload has no index to use on any of these systems for this specific query shape in " +
			"glasshouse's case, so its full-scan cost is architectural, not something the in-process fix " +
			"touches.\n" +
			"- **Single run, one machine.** These are single-run wall-clock numbers on the machine that " +
			"built this report, not averaged over many runs or multiple machines — real variance exists " +
			"that a single run doesn't capture. Treat the relative shape of the results as more meaningful " +
			"than the exact ops/sec figures.\n",
	)
	return b.String()
}

// --- glasshouse target --------------------------------------------------

type glasshouseTarget struct {
	client  *glasshouseserver.Client
	engine  *glasshousesql.Engine
	cmd     *exec.Cmd
	walPath string
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func newGlasshouseTarget(ctx context.Context) (*glasshouseTarget, func(), error) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		return nil, nil, err
	}
	storageDir := filepath.Join(repoRoot, "storage")
	buildCmd := exec.Command("cargo", "build", "--release", "--bin", "grpc_server")
	buildCmd.Dir = storageDir
	if out, err := buildCmd.CombinedOutput(); err != nil {
		return nil, nil, fmt.Errorf("building grpc_server: %w\n%s", err, out)
	}
	bin := filepath.Join(storageDir, "target", "release", "grpc_server")

	port, err := freePort()
	if err != nil {
		return nil, nil, err
	}
	tmpDir, err := os.MkdirTemp("", "glasshouse-benchmark")
	if err != nil {
		return nil, nil, err
	}
	walPath := filepath.Join(tmpDir, "bench.wal")

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cmd := exec.Command(bin, walPath, addr)
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	// Wait for the server to actually be reachable rather than guessing a
	// fixed delay — a release build's first-ever run can take longer to get
	// scheduled than a quick fixed sleep accounts for.
	client, err := glasshouseserver.Dial(addr)
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, nil, err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := client.CurrentVersion(ctx); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			return nil, nil, fmt.Errorf("grpc_server did not become reachable within 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	catalog, err := glasshousesql.OpenCatalog(filepath.Join(tmpDir, "catalog.json"))
	if err != nil {
		return nil, nil, err
	}
	engine := glasshousesql.NewEngine(catalog, client)
	if _, err := engine.Execute(ctx, "CREATE DATABASE bench"); err != nil {
		return nil, nil, err
	}
	if _, err := engine.Execute(ctx, "USE bench"); err != nil {
		return nil, nil, err
	}

	t := &glasshouseTarget{client: client, engine: engine, cmd: cmd, walPath: walPath}
	cleanup := func() {
		_ = client.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(tmpDir)
	}
	return t, cleanup, nil
}

func (g *glasshouseTarget) Name() string { return "glasshouse (gRPC)" }

func (g *glasshouseTarget) CreateTable(ctx context.Context, table string) error {
	_, err := g.engine.Execute(ctx, fmt.Sprintf("CREATE TABLE %s (id INTEGER, category TEXT)", table))
	return err
}

func (g *glasshouseTarget) Insert(ctx context.Context, table string, id int64, category string) error {
	_, err := g.engine.Execute(ctx, fmt.Sprintf("INSERT INTO %s VALUES (%d, '%s')", table, id, category))
	return err
}

func (g *glasshouseTarget) BeginTxn(ctx context.Context) error {
	_, err := g.engine.Execute(ctx, "BEGIN")
	return err
}

func (g *glasshouseTarget) CommitTxn(ctx context.Context) error {
	_, err := g.engine.Execute(ctx, "COMMIT")
	return err
}

func (g *glasshouseTarget) PointLookup(ctx context.Context, table string, id int64) (bool, error) {
	res, err := g.engine.Execute(ctx, fmt.Sprintf("SELECT * FROM %s WHERE id = %d", table, id))
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

func (g *glasshouseTarget) ScanFilter(ctx context.Context, table string, category string) (int, error) {
	res, err := g.engine.Execute(ctx, fmt.Sprintf("SELECT * FROM %s WHERE category = '%s'", table, category))
	if err != nil {
		return 0, err
	}
	return len(res.Rows), nil
}

func (g *glasshouseTarget) Close() error { return nil }

// --- glasshouse in-process (cgo/FFI) target -----------------------------

type glasshouseFFITarget struct {
	store  *ffistore.Store
	engine *glasshousesql.Engine
}

func newGlasshouseFFITarget(ctx context.Context) (*glasshouseFFITarget, func(), error) {
	tmpDir, err := os.MkdirTemp("", "glasshouse-benchmark-ffi")
	if err != nil {
		return nil, nil, err
	}
	walPath := filepath.Join(tmpDir, "bench-ffi.wal")

	store, err := ffistore.Open(walPath, 64)
	if err != nil {
		return nil, nil, fmt.Errorf("opening in-process store: %w", err)
	}
	catalog, err := glasshousesql.OpenCatalog(filepath.Join(tmpDir, "catalog.json"))
	if err != nil {
		return nil, nil, err
	}
	engine := glasshousesql.NewEngine(catalog, store)
	if _, err := engine.Execute(ctx, "CREATE DATABASE bench"); err != nil {
		return nil, nil, err
	}
	if _, err := engine.Execute(ctx, "USE bench"); err != nil {
		return nil, nil, err
	}

	t := &glasshouseFFITarget{store: store, engine: engine}
	cleanup := func() {
		_ = store.Close()
		_ = os.RemoveAll(tmpDir)
	}
	return t, cleanup, nil
}

func (g *glasshouseFFITarget) Name() string { return "glasshouse (in-process)" }

func (g *glasshouseFFITarget) CreateTable(ctx context.Context, table string) error {
	_, err := g.engine.Execute(ctx, fmt.Sprintf("CREATE TABLE %s (id INTEGER, category TEXT)", table))
	return err
}

func (g *glasshouseFFITarget) Insert(ctx context.Context, table string, id int64, category string) error {
	_, err := g.engine.Execute(ctx, fmt.Sprintf("INSERT INTO %s VALUES (%d, '%s')", table, id, category))
	return err
}

func (g *glasshouseFFITarget) BeginTxn(ctx context.Context) error {
	_, err := g.engine.Execute(ctx, "BEGIN")
	return err
}

func (g *glasshouseFFITarget) CommitTxn(ctx context.Context) error {
	_, err := g.engine.Execute(ctx, "COMMIT")
	return err
}

func (g *glasshouseFFITarget) PointLookup(ctx context.Context, table string, id int64) (bool, error) {
	res, err := g.engine.Execute(ctx, fmt.Sprintf("SELECT * FROM %s WHERE id = %d", table, id))
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

func (g *glasshouseFFITarget) ScanFilter(ctx context.Context, table string, category string) (int, error) {
	res, err := g.engine.Execute(ctx, fmt.Sprintf("SELECT * FROM %s WHERE category = '%s'", table, category))
	if err != nil {
		return 0, err
	}
	return len(res.Rows), nil
}

func (g *glasshouseFFITarget) Close() error { return nil }

// --- database/sql-backed targets (SQLite, PostgreSQL) -------------------

type sqlTarget struct {
	name       string
	db         *sql.DB
	tx         *sql.Tx
	createStmt string // Sprintf template: table name -> CREATE TABLE statement
}

// newSQLiteTarget uses a real on-disk file, not ":memory:" — an in-memory
// SQLite database never calls fsync at all, which would make it durability-
// free and give it an unfair, architecturally-meaningless speed advantage
// over glasshouse and PostgreSQL, both of which genuinely fsync every
// commit. Default settings (journal mode DELETE, synchronous FULL) are
// SQLite's own real durability guarantee, the honest comparison point.
func newSQLiteTarget() (*sqlTarget, error) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("glasshouse-benchmark-sqlite-%d.db", os.Getpid()))
	_ = os.Remove(path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	return &sqlTarget{name: "SQLite", db: db, createStmt: "CREATE TABLE %s (id INTEGER PRIMARY KEY, category TEXT)"}, nil
}

func newPostgresTarget(dsn string) (*sqlTarget, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		return nil, err
	}
	return &sqlTarget{name: "PostgreSQL", db: db, createStmt: "CREATE TABLE %s (id BIGINT PRIMARY KEY, category TEXT)"}, nil
}

func (s *sqlTarget) Name() string { return s.name }

func (s *sqlTarget) exec(ctx context.Context, query string) error {
	if s.tx != nil {
		_, err := s.tx.ExecContext(ctx, query)
		return err
	}
	_, err := s.db.ExecContext(ctx, query)
	return err
}

func (s *sqlTarget) CreateTable(ctx context.Context, table string) error {
	// PostgreSQL is a real persistent server (unlike glasshouse's fresh
	// throwaway WAL and SQLite's freshly-created file), so a rerun against
	// the same instance needs this cleared first.
	if err := s.exec(ctx, fmt.Sprintf("DROP TABLE IF EXISTS %s", table)); err != nil {
		return err
	}
	return s.exec(ctx, fmt.Sprintf(s.createStmt, table))
}

func (s *sqlTarget) Insert(ctx context.Context, table string, id int64, category string) error {
	return s.exec(ctx, fmt.Sprintf("INSERT INTO %s VALUES (%d, '%s')", table, id, category))
}

func (s *sqlTarget) BeginTxn(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	s.tx = tx
	return nil
}

func (s *sqlTarget) CommitTxn(ctx context.Context) error {
	err := s.tx.Commit()
	s.tx = nil
	return err
}

func (s *sqlTarget) PointLookup(ctx context.Context, table string, id int64) (bool, error) {
	row := s.db.QueryRowContext(ctx, fmt.Sprintf("SELECT id FROM %s WHERE id = %d", table, id))
	var got int64
	err := row.Scan(&got)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *sqlTarget) ScanFilter(ctx context.Context, table string, category string) (int, error) {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("SELECT id FROM %s WHERE category = '%s'", table, category))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	return count, rows.Err()
}

func (s *sqlTarget) Close() error { return s.db.Close() }

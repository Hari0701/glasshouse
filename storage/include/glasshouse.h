// Hand-written to match storage/src/ffi.rs exactly (not generated — this
// crate's surface is small and stable enough that a generator like cbindgen
// would be one more moving part for little benefit at this size; keep this
// in sync with ffi.rs by hand, and the Rust side's own doc comments explain
// the conventions below).
//
// Conventions:
// - Every function returns 0 on success, -1 on error. On error, *err_out is
//   set to a newly allocated, NUL-terminated string the caller must free
//   with glasshouse_free_string. On success *err_out is set to NULL.
// - A Range-shaped result is one flat buffer of back-to-back
//   (uint64_t key, value_size bytes value) records, freed with
//   glasshouse_free_buffer.
#ifndef GLASSHOUSE_H
#define GLASSHOUSE_H

#include <stddef.h>
#include <stdint.h>

typedef struct GlasshouseHandle GlasshouseHandle;

size_t glasshouse_value_size(void);

GlasshouseHandle *glasshouse_open(const char *wal_path, size_t buffer_pool_capacity, char **err_out);
void glasshouse_close(GlasshouseHandle *handle);

int glasshouse_insert(GlasshouseHandle *handle, uint64_t key, const uint8_t *value, size_t value_len, char **err_out);
int glasshouse_get(GlasshouseHandle *handle, uint64_t key, uint8_t *out_value, int *out_found, char **err_out);
uint8_t *glasshouse_range(GlasshouseHandle *handle, uint64_t start, uint64_t end, size_t *out_count, char **err_out);
void glasshouse_free_buffer(uint8_t *buf, size_t count);

int glasshouse_get_as_of(GlasshouseHandle *handle, uint64_t key, uint64_t version, uint8_t *out_value, int *out_found, char **err_out);
uint8_t *glasshouse_range_as_of(GlasshouseHandle *handle, uint64_t start, uint64_t end, uint64_t version, size_t *out_count, char **err_out);

int glasshouse_current_version(GlasshouseHandle *handle, uint64_t *out_version, char **err_out);

int glasshouse_begin_txn(GlasshouseHandle *handle, uint64_t *out_txn_id, char **err_out);
int glasshouse_insert_txn(GlasshouseHandle *handle, uint64_t txn_id, uint64_t key, const uint8_t *value, size_t value_len, char **err_out);
int glasshouse_get_txn(GlasshouseHandle *handle, uint64_t txn_id, uint64_t key, uint8_t *out_value, int *out_found, char **err_out);
uint8_t *glasshouse_range_txn(GlasshouseHandle *handle, uint64_t txn_id, uint64_t start, uint64_t end, size_t *out_count, char **err_out);
int glasshouse_commit_txn(GlasshouseHandle *handle, uint64_t txn_id, char **err_out);
int glasshouse_rollback_txn(GlasshouseHandle *handle, uint64_t txn_id, char **err_out);

void glasshouse_free_string(char *s);

#endif

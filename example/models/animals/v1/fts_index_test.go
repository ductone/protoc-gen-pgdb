package v1

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ductone/protoc-gen-pgdb/internal/pgtest"
	pgdb_v1 "github.com/ductone/protoc-gen-pgdb/pgdb/v1"
)

func ftsIndexes(d pgdb_v1.Descriptor) (defaultIdx, declaredIdx *pgdb_v1.Index) {
	for _, idx := range d.Indexes() {
		if !slices.Contains(idx.Columns, "pb$fts_data") {
			continue
		}
		if len(idx.Columns) == 2 {
			defaultIdx = idx
		} else {
			declaredIdx = idx
		}
	}
	return defaultIdx, declaredIdx
}

// TestDeclaredFTSDataIndex verifies a declared index can name fts_data and that
// drop_fts_data_index turns the auto-generated (tenant_id, fts_data) index into
// a tombstone.
func TestDeclaredFTSDataIndex(t *testing.T) {
	d := (*Gadget)(nil).DBReflect(pgdb_v1.DialectV13).Descriptor()
	defaultIdx, declaredIdx := ftsIndexes(d)

	require.NotNil(t, defaultIdx, "the default fts_data index is still emitted so schema apply can drop it")
	require.True(t, defaultIdx.IsDropped, "Gadget sets drop_fts_data_index")

	require.NotNil(t, declaredIdx)
	require.False(t, declaredIdx.IsDropped)
	require.Equal(t, pgdb_v1.MessageOptions_Index_INDEX_METHOD_BTREE_GIN, declaredIdx.Method)
	require.Equal(t, []string{"pb$tenant_id", "pb$category_id", "pb$fts_data"}, declaredIdx.Columns)

	petDefault, petDeclared := ftsIndexes((*Pet)(nil).DBReflect(pgdb_v1.DialectV13).Descriptor())
	require.NotNil(t, petDefault)
	require.False(t, petDefault.IsDropped, "Pet does not set drop_fts_data_index")
	require.Nil(t, petDeclared)
}

// TestDeclaredFTSDataIndexSchema creates the Gadget table, checks only the
// declared GIN index on fts_data exists, and checks the migration from a table
// that still has the default (tenant_id, fts_data) index drops it.
func TestDeclaredFTSDataIndexSchema(t *testing.T) {
	ctx := context.Background()
	pg, err := pgtest.Start()
	require.NoError(t, err)
	defer pg.Stop()

	_, err = pg.DB.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS btree_gin")
	require.NoError(t, err)

	schema, err := pgdb_v1.CreateSchema(&Gadget{}, pgdb_v1.DialectV13)
	require.NoError(t, err)
	for _, line := range schema {
		require.NotContains(t, line, "CREATE INDEX CONCURRENTLY IF NOT EXISTS \"pbidx_fts_data_",
			"the dropped default index must not be created")
		_, err := pg.DB.Exec(ctx, line)
		require.NoErrorf(t, err, "failed to execute sql: '\n%s\n'", line)
	}

	m, err := pgdb_v1.Migrations(ctx, pg.DB, &Gadget{}, pgdb_v1.DialectV13)
	require.NoError(t, err)
	require.Len(t, m, 0)

	d := (*Gadget)(nil).DBReflect(pgdb_v1.DialectV13).Descriptor()
	table := d.TableName()
	defaultIdx, declaredIdx := ftsIndexes(d)

	indexDefs := func() map[string]string {
		rows, err := pg.DB.Query(ctx, "SELECT indexname, indexdef FROM pg_indexes WHERE tablename = $1", table)
		require.NoError(t, err)
		defer rows.Close()
		rv := map[string]string{}
		for rows.Next() {
			var name, def string
			require.NoError(t, rows.Scan(&name, &def))
			rv[name] = def
		}
		require.NoError(t, rows.Err())
		return rv
	}
	defs := indexDefs()
	require.NotContains(t, defs, defaultIdx.Name)
	require.Contains(t, defs, declaredIdx.Name)
	require.Contains(t, defs[declaredIdx.Name], `USING gin ("pb$tenant_id", "pb$category_id", "pb$fts_data")`)

	// A table created before drop_fts_data_index still has the default index.
	_, err = pg.DB.Exec(ctx, fmt.Sprintf(
		`CREATE INDEX %s ON %s USING gin ("pb$tenant_id", "pb$fts_data")`, defaultIdx.Name, table))
	require.NoError(t, err)

	m, err = pgdb_v1.Migrations(ctx, pg.DB, &Gadget{}, pgdb_v1.DialectV13)
	require.NoError(t, err)
	require.Len(t, m, 1)
	require.Contains(t, m[0], "DROP INDEX")
	require.Contains(t, m[0], defaultIdx.Name)
	for _, line := range m {
		_, err := pg.DB.Exec(ctx, line)
		require.NoErrorf(t, err, "failed to execute migration sql: '\n%s\n'", line)
	}

	m, err = pgdb_v1.Migrations(ctx, pg.DB, &Gadget{}, pgdb_v1.DialectV13)
	require.NoError(t, err)
	require.Len(t, m, 0)
	require.NotContains(t, indexDefs(), defaultIdx.Name)
}

package memory

import (
	"database/sql"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// updateShapeEnv makes TestSchemaShape_파일은_이전_결과와_같다 rewrite schema_shape.txt from the migration.
const updateShapeEnv = "UPDATE_SCHEMA_SHAPE"

const regenerateShape = updateShapeEnv + "=1 go test ./internal/memory -run 'TestSchemaShape_파일은'"

// expectedShape is the shape migrate gives an empty in-memory DB, with after run on it first.
func expectedShape(after ...string) (schemaShape, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return schemaShape{}, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		return schemaShape{}, err
	}
	for _, q := range after {
		if _, err := db.Exec(q); err != nil {
			return schemaShape{}, err
		}
	}
	return readShape(db)
}

// shapeText is sh as schema_shape.txt holds it.
func shapeText(sh schemaShape) string {
	lines := slices.Sorted(maps.Keys(sh.objects))
	lines = append(lines, slices.Sorted(maps.Keys(sh.columns))...)
	slices.Sort(lines)
	return "version=" + strconv.Itoa(sh.version) + "\n" + strings.Join(lines, "\n") + "\n"
}

func TestSchemaShape_파일은_이전_결과와_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	sh, err := expectedShape()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(updateShapeEnv) != "" {
		if err := os.WriteFile("schema_shape.txt", []byte(shapeText(sh)), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got, want := schemaShapeText, shapeText(sh); got != want {
		t.Fatalf("schema_shape.txt differs from what migrate gives; regenerate it with:\n%s\ngot:\n%s\nwant:\n%s", regenerateShape, got, want)
	}
	if !maps.Equal(wantShape().objects, sh.objects) || !maps.Equal(wantShape().columns, sh.columns) || wantShape().version != sh.version {
		t.Fatalf("the file reads back as another shape: %+v", wantShape())
	}
}

func TestSchemaShape_이전이_바뀌면_파일과_다르다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, change := range map[string]string{
		"table":  `CREATE TABLE later(x)`,
		"column": `ALTER TABLE memories ADD COLUMN later TEXT`,
		"index":  `DROP INDEX memories_topic`,
	} {
		sh, err := expectedShape(change)
		if err != nil {
			t.Fatal(err)
		}
		if shapeText(sh) == schemaShapeText {
			t.Errorf("%s: a changed migration still equals the file", name)
		}
	}
}

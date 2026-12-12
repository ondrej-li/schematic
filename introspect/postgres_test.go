package introspect_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ondrej-li/schematic/introspect"
)

func TestParseTriggerDef(t *testing.T) {
	def := "CREATE TRIGGER trg_timber_lots_updated_at BEFORE INSERT OR UPDATE ON public.timber_lots FOR EACH ROW WHEN ((new.status IS DISTINCT FROM old.status)) EXECUTE FUNCTION set_updated_at()"
	tr := introspect.ParseTriggerDef("trg_timber_lots_updated_at", def)

	if tr.Timing != "BEFORE" {
		t.Fatalf("expected BEFORE, got %q", tr.Timing)
	}
	if !reflect.DeepEqual(tr.Events, []string{"INSERT", "UPDATE"}) {
		t.Fatalf("unexpected events: %+v", tr.Events)
	}
	if tr.ForEach != "ROW" {
		t.Fatalf("expected ROW, got %q", tr.ForEach)
	}
	if tr.Function != "set_updated_at()" {
		t.Fatalf("expected set_updated_at(), got %q", tr.Function)
	}
	if tr.When == "" {
		t.Fatal("expected non-empty WHEN clause")
	}
}

// fakeRows implements pgx.Rows for deterministic offline testing of pg_catalog introspection.
type fakeRows struct {
	pgx.Rows
	data [][]any
	idx  int
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeRows) Next() bool {
	if r.idx >= len(r.data) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRows) Scan(dest ...any) error {
	row := r.data[r.idx-1]
	if len(dest) != len(row) {
		return fmt.Errorf("scan mismatch: %d dest vs %d cols", len(dest), len(row))
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(row[i]))
	}
	return nil
}

type fakeCatalogDB struct{}

func (f *fakeCatalogDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "FROM pg_extension"):
		return &fakeRows{data: [][]any{{"postgis", "public"}}}, nil
	case strings.Contains(sql, "FROM pg_proc"):
		return &fakeRows{}, nil
	case strings.Contains(sql, "FROM pg_class"):
		return &fakeRows{data: [][]any{
			{uint32(101), "timber_lots", "public", ""},
			{uint32(102), "spatial_ref_sys", "public", ""}, // must be excluded
		}}, nil
	case strings.Contains(sql, "FROM pg_attribute"):
		return &fakeRows{data: [][]any{
			{"id", "uuid", false, "gen_random_uuid()", ""},
			{"location_point", "geography(Point,4326)", false, "", ""},
		}}, nil
	case strings.Contains(sql, "FROM pg_index"):
		return &fakeRows{data: [][]any{
			{"idx_timber_lots_location_gist", "gist", false, true, "", []string{"location_point"}},
		}}, nil
	case strings.Contains(sql, "FROM pg_constraint"):
		return &fakeRows{data: [][]any{
			{"pk_timber_lots", "p", []string{"id"}, "", "", []string{}, "a", "a", "PRIMARY KEY (id)", false},
			{"chk_timber_lots_status_enum", "c", []string{"status"}, "", "", []string{}, "a", "a", "CHECK ((status = ANY (ARRAY['draft'::text]))) NOT VALID", true},
		}}, nil
	case strings.Contains(sql, "FROM pg_trigger"):
		return &fakeRows{}, nil
	default:
		return nil, fmt.Errorf("unexpected query: %s", sql)
	}
}

func TestFromConnIntrospectsInvalidIndexAndNotValidConstraint(t *testing.T) {
	snap, err := introspect.FromConn(context.Background(), &fakeCatalogDB{}, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("FromConn failed: %v", err)
	}

	if len(snap.Extensions) != 1 || snap.Extensions[0].Name != "postgis" {
		t.Fatalf("unexpected extensions: %+v", snap.Extensions)
	}
	if len(snap.Tables) != 1 || snap.Tables[0].Name != "timber_lots" {
		t.Fatalf("expected only timber_lots (spatial_ref_sys excluded), got %+v", snap.Tables)
	}

	tbl := snap.Tables[0]
	if loc := tbl.FindColumn("location_point"); loc == nil || loc.Type != "geography(Point, 4326)" {
		t.Fatalf("expected canonical PostGIS type, got %+v", loc)
	}
	if id := tbl.FindColumn("id"); id == nil || !id.PrimaryKey {
		t.Fatalf("expected id PrimaryKey=true, got %+v", id)
	}
	if len(tbl.Indexes) != 1 || !tbl.Indexes[0].Invalid || tbl.Indexes[0].Method != "gist" {
		t.Fatalf("expected invalid gist index to be captured, got %+v", tbl.Indexes)
	}
	var sawNotValid bool
	for _, c := range tbl.Constraints {
		if c.Name == "chk_timber_lots_status_enum" && c.NotValid {
			sawNotValid = true
		}
	}
	if !sawNotValid {
		t.Fatalf("expected NOT VALID constraint flag to be preserved, got %+v", tbl.Constraints)
	}
}

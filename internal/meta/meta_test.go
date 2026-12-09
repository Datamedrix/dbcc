package meta

import "testing"

func TestPathWithName(t *testing.T) {
	cur := Path{Conn: "c", Database: "db", Schema: "s"}
	cases := []struct {
		parts   []string
		schemas bool
		want    Path
		ok      bool
	}{
		{[]string{"t"}, true, Path{"c", "db", "s", "t"}, true},
		{[]string{"x", "t"}, true, Path{"c", "db", "x", "t"}, true},
		{[]string{"d", "x", "t"}, true, Path{"c", "d", "x", "t"}, true},
		{[]string{"t"}, false, Path{"c", "db", "s", "t"}, true},
		{[]string{"d", "t"}, false, Path{"c", "d", "s", "t"}, true},
		{[]string{"d", "x", "t"}, false, Path{}, false},
		{[]string{"a", "d", "x", "t"}, true, Path{}, false},
		{nil, true, Path{}, false},
	}
	for _, c := range cases {
		got, ok := cur.WithName(c.parts, c.schemas)
		if ok != c.ok || got != c.want {
			t.Errorf("WithName(%q, %v) = %+v %v, want %+v %v", c.parts, c.schemas, got, ok, c.want, c.ok)
		}
	}
}

func TestMatchObject(t *testing.T) {
	objs := []Object{{Name: "Orders"}, {Name: "items"}, {Name: "ITEMS"}, {Name: "Items"}}
	if o, ok := MatchObject(objs, "orders"); !ok || o.Name != "Orders" {
		t.Errorf("case-insensitive: %v %v", o, ok)
	}
	if o, ok := MatchObject(objs, "ITEMS"); !ok || o.Name != "ITEMS" {
		t.Errorf("exact wins: %v %v", o, ok)
	}
	if _, ok := MatchObject(objs, "iTeMs"); ok {
		t.Error("ambiguous case-insensitive match accepted")
	}
	if _, ok := MatchObject(objs, "nope"); ok {
		t.Error("missing object found")
	}
}

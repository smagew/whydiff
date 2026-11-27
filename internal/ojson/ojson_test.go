package ojson

import (
	"encoding/json"
	"testing"
)

// What JSON.stringify writes for these values, checked in Node:
//
//	JSON.stringify({ b: 1, a: '<x>&', s: 'a\u2028b', q: '\\u2028' })
//	JSON.stringify({ z: [1, { y: 2 }] }, null, 2)
func TestMatchesJSONStringify(t *testing.T) {
	o := New()
	o.Set("b", 1)
	o.Set("a", "<x>&")
	o.Set("s", "a\u2028b")
	o.Set("q", "\\u2028")
	got, err := Stringify(o, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"b\":1,\"a\":\"<x>&\",\"s\":\"a\u2028b\",\"q\":\"\\\\u2028\"}"
	if got != want {
		t.Fatalf("compact\n got %q\nwant %q", got, want)
	}
	z := New()
	inner := New()
	inner.Set("y", 2)
	z.Set("z", []any{1, inner})
	got, _ = Stringify(z, 2)
	want = "{\n  \"z\": [\n    1,\n    {\n      \"y\": 2\n    }\n  ]\n}"
	if got != want {
		t.Fatalf("indented\n got %q\nwant %q", got, want)
	}
}

func TestOrderSurvivesARoundTrip(t *testing.T) {
	var o Object
	if err := json.Unmarshal([]byte(`{"z":1,"a":{"k":[1,2]},"m":"x","a":3}`), &o); err != nil {
		t.Fatal(err)
	}
	o.Set("m", "y") // an existing key keeps its place
	o.Set("new", true)
	got, _ := Stringify(&o, 0)
	if want := `{"z":1,"a":3,"m":"y","new":true}`; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

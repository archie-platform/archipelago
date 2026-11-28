package main

import (
	"errors"
	"testing"

	"github.com/archie-platform/archipelago/sdk/secretengine"
)

func TestLookup(t *testing.T) {
	doc, err := parse("secrets.yaml", []byte("token: s3cret\nport: 5432\nnested: {a: 1}\nempty: \"\"\nnil: null\nkey: |\n  line one\n  line two\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key, want string
		missing   bool
	}{
		{key: "token", want: "s3cret"},
		{key: "port", want: "5432"},
		{key: "nested", want: `{"a":1}`},
		{key: "key", want: "line one\nline two\n"},
		{key: "empty", missing: true},
		{key: "nil", missing: true},
		{key: `"] --output x`, missing: true},
	} {
		got, err := lookup(doc, tc.key)
		if tc.missing != errors.Is(err, secretengine.ErrNotFound) || got != tc.want {
			t.Errorf("lookup(%q) = %q, %v", tc.key, got, err)
		}
	}
}

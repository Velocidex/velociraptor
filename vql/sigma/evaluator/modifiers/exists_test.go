package modifiers

import (
	"context"
	"testing"

	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"
)

func TestResolveExists(t *testing.T) {
	want, err := ResolveExists([]string{Exists}, []any{true})
	if err != nil || !want {
		t.Fatalf("expected (true, nil), got (%v, %v)", want, err)
	}

	want, err = ResolveExists([]string{Exists}, []any{false})
	if err != nil || want {
		t.Fatalf("expected (false, nil), got (%v, %v)", want, err)
	}

	invalidCombos := [][]string{
		{Exists, "contains"},
		{"contains", Exists},
		{Exists, "cased"},
		{"cased", Exists},
		{Exists, "all"},
		{FieldRef, Exists},
		{Exists, "re"},
	}
	for _, combo := range invalidCombos {
		if _, err := ResolveExists(combo, []any{true}); err == nil {
			t.Errorf("expected ResolveExists error for %v", combo)
		}
		if _, err := GetModifiers(combo); err == nil {
			t.Errorf("expected GetModifiers error for %v", combo)
		}
	}

	invalidValues := [][]any{
		{},
		{true, false},
		{"true"},
		{"yes"},
		{1},
		{nil},
	}
	for _, vals := range invalidValues {
		if _, err := ResolveExists([]string{Exists}, vals); err == nil {
			t.Errorf("expected ResolveExists error for expected=%v", vals)
		}
	}
}

func TestExistsModifierModify(t *testing.T) {
	scope := vfilter.NewScope()
	ctx := context.Background()

	mods, err := GetModifiers([]string{Exists})
	if err != nil {
		t.Fatalf("GetModifiers([exists]) unexpected error: %v", err)
	}
	if len(mods) != 1 {
		t.Fatalf("expected 1 modifier, got %d", len(mods))
	}

	cases := []struct {
		name     string
		values   []any
		expected []any
		want     bool
	}{
		{"present string wants true", []any{"hello"}, []any{true}, true},
		{"present string wants false", []any{"hello"}, []any{false}, false},
		{"empty string exists", []any{""}, []any{true}, true},
		{"zero int exists", []any{0}, []any{true}, true},
		{"false bool exists", []any{false}, []any{true}, true},
		{"missing field wants true", nil, []any{true}, false},
		{"missing field wants false", nil, []any{false}, true},
		{"null value treated as absent wants true", []any{types.Null{}}, []any{true}, false},
		{"null value treated as absent wants false", []any{types.Null{}}, []any{false}, true},
		{"nil value treated as absent wants false", []any{nil}, []any{false}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := mods[0].Modify(ctx, scope, tc.values, tc.expected)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := len(out) > 0 && scope.Bool(out[0])
			if got != tc.want {
				t.Fatalf("got %v, want %v (out=%v)", got, tc.want, out)
			}
		})
	}
}

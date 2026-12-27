package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseFixtureYAMLFields(t *testing.T) {
	fixture, err := parseFixture([]byte(`Queries:
  - SELECT * FROM scope()
Parameters: {Example: value}
Transforms:
  - Search: before
    Replace: after
ConfigMerges: [merge]
ConfigPatches: [patch]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(fixture.Queries) != 1 || fixture.Queries[0].Query != "SELECT * FROM scope()" {
		t.Fatalf("unexpected queries: %#v", fixture.Queries)
	}
	if fixture.Parameters["Example"] != "value" ||
		len(fixture.Transforms) != 1 || fixture.Transforms[0].Search != "before" ||
		fixture.Transforms[0].Replace != "after" || len(fixture.ConfigMerges) != 1 ||
		len(fixture.ConfigPatches) != 1 {
		t.Fatalf("unexpected fixture: %#v", fixture)
	}
}

func TestGoldenFiles(t *testing.T) {
	root := t.TempDir()
	_, err := goldenFiles(filepath.Join(root, "missing"), "")
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = goldenFiles(root, "")
	require.ErrorContains(t, err, "no golden tests")

	sub := filepath.Join(root, "suite")
	require.NoError(t, os.Mkdir(sub, 0700))
	for _, name := range []string{"b.in.yaml", "a.in.yaml", "a.out.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(sub, name), nil, 0600))
	}
	_, err = goldenFiles(root, "unknown")
	require.ErrorContains(t, err, "no golden tests")

	files, err := goldenFiles(root, "")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(sub, "a.in.yaml"), filepath.Join(sub, "b.in.yaml")}, files)
	files, err = goldenFiles(root, "b")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(sub, "b.in.yaml")}, files)
}

func TestRejectEmptyGoldenQueries(t *testing.T) {
	for _, input := range []string{"{}", "Queries: []", "Queries: [' ']", "Queries: [SELECT 1, {}]"} {
		_, err := parseFixture([]byte(input))
		require.Error(t, err, "fixture %q", input)
	}
}

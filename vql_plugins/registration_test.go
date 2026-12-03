package plugins

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Plugins and functions that must be registered on each platform.
//
// Platform specific plugins are registered by packages that only some
// plugins_<goos>.go files import, so moving a plugin between packages can
// silently drop it from a platform: the build succeeds, CI on Linux
// passes, and artifacts on the other platform just get "Plugin not
// found" (or, through process_tracker_*, empty results). This test checks
// registration statically for every platform from any host, without
// cross-compiling.
var requiredRegistrations = []struct {
	name      string
	platforms []string
}{
	// pslist moved to vql/linux in #5157, which only Linux imports.
	// The process_tracker_* fallback and Linux.Sys.Pslist (alias
	// MacOS.Sys.Pslist) depend on it on every non-Windows platform.
	{"pslist", []string{"linux/amd64", "darwin/amd64", "darwin/arm64",
		"freebsd/amd64", "windows/amd64"}},
}

// Composite literal types that carry a VQL plugin or function name.
var registrationTypes = map[string]bool{
	"PluginInfo":        true,
	"FunctionInfo":      true,
	"GenericListPlugin": true,
	"GenericFunction":   true,
}

func TestPluginRegistrationPerPlatform(t *testing.T) {
	root, module := findModule(t)

	for _, platform := range uniquePlatforms() {
		parts := strings.SplitN(platform, "/", 2)
		registered := registeredNames(t, root, module, parts[0], parts[1])

		for _, req := range requiredRegistrations {
			if !contains(req.platforms, platform) {
				continue
			}
			if _, ok := registered[req.name]; !ok {
				t.Errorf("%v is not registered on %v: no package imported by "+
					"vql_plugins for this platform defines it", req.name, platform)
			}
		}
	}
}

// registeredNames walks the in-module import graph of vql_plugins as the
// Go toolchain would resolve it for goos/goarch and collects the names
// of all VQL plugins and functions defined along the way.
func registeredNames(t *testing.T, root, module, goos, goarch string) map[string]string {
	ctx := build.Default
	ctx.GOOS = goos
	ctx.GOARCH = goarch
	ctx.CgoEnabled = true
	ctx.BuildTags = []string{"server_vql", "extras", "release"}

	result := make(map[string]string)
	seen := make(map[string]bool)
	queue := []string{module + "/vql_plugins"}
	fset := token.NewFileSet()

	for len(queue) > 0 {
		pkg_path := queue[0]
		queue = queue[1:]
		if seen[pkg_path] {
			continue
		}
		seen[pkg_path] = true

		dir := filepath.Join(root, filepath.FromSlash(
			strings.TrimPrefix(pkg_path, module)))
		pkg, err := ctx.ImportDir(dir, 0)
		if err != nil {
			t.Fatalf("%v/%v: loading %v: %v", goos, goarch, pkg_path, err)
		}

		for _, imp := range pkg.Imports {
			if strings.HasPrefix(imp, module+"/") {
				queue = append(queue, imp)
			}
		}

		for _, name := range append(pkg.GoFiles, pkg.CgoFiles...) {
			filename := filepath.Join(dir, name)
			file, err := parser.ParseFile(fset, filename, nil, 0)
			if err != nil {
				t.Fatalf("parsing %v: %v", filename, err)
			}
			for _, plugin := range namesInFile(file) {
				result[plugin] = filename
			}
		}
	}
	return result
}

func namesInFile(file *ast.File) (result []string) {
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || !registrationTypes[typeName(lit.Type)] {
			return true
		}
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok || (key.Name != "Name" && key.Name != "PluginName") {
				continue
			}
			value, ok := kv.Value.(*ast.BasicLit)
			if ok && value.Kind == token.STRING {
				result = append(result, strings.Trim(value.Value, "\"`"))
			}
		}
		return true
	})
	return result
}

func typeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return typeName(t.X)
	}
	return ""
}

func findModule(t *testing.T) (root, module string) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^module\s+(\S+)`).FindSubmatch(data)
	if m == nil {
		t.Fatal("no module line in go.mod")
	}
	return root, string(m[1])
}

func uniquePlatforms() (result []string) {
	for _, req := range requiredRegistrations {
		for _, p := range req.platforms {
			if !contains(result, p) {
				result = append(result, p)
			}
		}
	}
	return result
}

func contains(list []string, item string) bool {
	for _, i := range list {
		if i == item {
			return true
		}
	}
	return false
}

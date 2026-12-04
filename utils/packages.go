package utils

import (
	"path/filepath"
	"runtime"
	"strings"
)

var (
	ProjectRoot = projectRoot()
)

func projectRoot() string {
	_, file, _, _ := runtime.Caller(0)
	res := filepath.Dir(filepath.Dir(file)) + string(filepath.Separator)
	res = strings.ReplaceAll(res, "\\", "/")
	return res
}

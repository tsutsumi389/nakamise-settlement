package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	self = "github.com/tsutsumi389/nakamise-settlement/internal/"
	kit  = "github.com/tsutsumi389/nakamise-service-kit/"
)

// TestImports は、業務ルールがDBや通信に依存しないことを守る。
// domain は標準ライブラリだけ、usecase はそれに domain と authn を加えたものだけを使える。
func TestImports(t *testing.T) {
	allowed := map[string][]string{
		"domain":  {},
		"usecase": {self + "domain", kit + "authn"},
	}
	forbiddenStd := []string{"database/sql", "net/http"}
	for layer, extra := range allowed {
		files := 0
		err := filepath.WalkDir(layer, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			files++
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				name, _ := strconv.Unquote(imp.Path.Value)
				first, _, _ := strings.Cut(name, "/")
				ok := !strings.Contains(first, ".") // 標準ライブラリ
				for _, p := range forbiddenStd {
					ok = ok && name != p
				}
				for _, p := range extra {
					ok = ok || name == p || strings.HasPrefix(name, p+"/")
				}
				if !ok {
					t.Errorf("%s は %s を使えません", path, name)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if files == 0 {
			t.Errorf("%s が見つかりません", layer)
		}
	}
}

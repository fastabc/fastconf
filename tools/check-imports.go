//go:build ignore

// Check actual Go imports, including files for other platforms. Run via make deps-check.
package main

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type modules map[string]struct{ Path string }

func (mods modules) owner(name string, byImport bool) string {
	best, owner := -1, ""
	for dir, mod := range mods {
		prefix := dir
		if byImport {
			prefix = mod.Path
		} else if dir == "." {
			prefix = ""
		}
		if len(prefix) > best && (prefix == "" || name == prefix || strings.HasPrefix(name, prefix+"/")) {
			best, owner = len(prefix), dir
		}
	}
	return owner
}

func check() error {
	var mods modules
	if err := json.NewDecoder(os.Stdin).Decode(&mods); err != nil {
		return err
	}
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", "*.go")
	cmd.Stderr = os.Stderr
	files, err := cmd.Output()
	if err != nil {
		return err
	}
	for _, file := range strings.Split(string(files), "\x00") {
		if file == "" || strings.HasSuffix(file, "_test.go") || strings.HasPrefix(file, "benchmarks/") {
			continue
		}
		if _, err := os.Lstat(file); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		owner := mods.owner(file, false)
		src := token.NewFileSet()
		f, err := parser.ParseFile(src, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			target, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: %w", src.Position(spec.Pos()), err)
			}
			if !strings.Contains(target+"/", "/internal/") {
				continue
			}
			if dest := mods.owner(target, true); dest != "" && dest != owner {
				return fmt.Errorf("%s: %s imports cross-module internal: %s", src.Position(spec.Pos()), owner, target)
			}
		}
	}
	return nil
}

func main() {
	if err := check(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

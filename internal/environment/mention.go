package environment

import (
	"context"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
)

// MentionPaths 只在工作区指定的单层目录中补全名称，不打开文件或跟随符号链接。
func MentionPaths(ctx context.Context, root *os.Root, prefix string) []string {
	if root == nil || ctx.Err() != nil {
		return nil
	}
	base, partial := path.Split(prefix)
	parent := "."
	if base != "" {
		parent = strings.TrimSuffix(base, "/")
		if !visiblePath(parent) {
			return nil
		}
	}
	dir, err := openDirectory(root, parent)
	if err != nil {
		return nil
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		return nil
	}
	defer f.Close()
	// 补全只看一批名称，避免大目录的全量排序和递归遍历。
	names, _ := f.Readdirnames(512)
	slices.Sort(names)
	var paths []string
	for _, name := range names {
		if ctx.Err() != nil {
			return nil
		}
		if !strings.HasPrefix(name, partial) || !visiblePath(base+name) ||
			strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
			continue
		}
		info, err := dir.Lstat(name)
		if err != nil || !info.Mode().IsRegular() && !info.IsDir() {
			continue
		}
		if info.IsDir() {
			name += "/"
		}
		paths = append(paths, base+name)
		if len(paths) == 5 {
			break
		}
	}
	return paths
}

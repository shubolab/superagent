package environment

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/shubolab/superagent/internal/contract"
)

// 逐级固定目录，拒绝符号链接，避免借助别名进入隐藏目录。
func openDirectory(root *os.Root, name string) (*os.Root, error) {
	dir, err := root.OpenRoot(".")
	if err != nil || name == "." {
		return dir, err
	}
	for _, part := range strings.Split(name, "/") {
		info, err := dir.Lstat(part)
		if err != nil || !info.IsDir() {
			dir.Close()
			return nil, contract.ErrAccessDenied
		}
		next, err := dir.OpenRoot(part)
		dir.Close()
		if err != nil {
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			return nil, contract.ErrAccessDenied
		}
		dir = next
	}
	return dir, nil
}

func (c *codingCall) load(dir *os.Root, name string) ([]byte, os.FileInfo, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, nil, err
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, contract.ErrAccessDenied
	}
	file, err := openNonblocking(dir, name)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, nil, contract.ErrAccessDenied
	}
	left := c.req.Limits.MaxScanBytes - c.grant.scanned.Load()
	if uint64(info.Size()) > left {
		return nil, nil, contract.ErrReadLimit
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(left)))
	c.grant.scanned.Add(uint64(len(data)))
	if err != nil {
		return nil, nil, err
	}
	now, err := file.Stat()
	if err != nil || now.Size() != int64(len(data)) || !now.ModTime().Equal(info.ModTime()) {
		return nil, nil, errors.New("读取期间文件已改变")
	}
	return data, info, nil
}

func isText(data []byte) bool { return !bytes.Contains(data, []byte{0}) && utf8.Valid(data) }

func (c *codingCall) read(a codingArgs) (string, error) {
	dir, err := openDirectory(c.grant.root, path.Dir(a.Path))
	if err != nil {
		return "", err
	}
	defer dir.Close()
	data, _, err := c.load(dir, path.Base(a.Path))
	if err != nil {
		return "", err
	}
	if !isText(data) {
		return "", errors.New("仅支持 UTF-8 文本")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "sha256=%s bytes=%d\n", contract.HashBytes(data), len(data))
	n := 1
	for line := range strings.SplitSeq(string(data), "\n") {
		if n < a.Start {
			n++
			continue
		}
		if n-a.Start >= a.Limit || out.Len() >= pageBytes {
			fmt.Fprintf(&out, "继续读取 start=%d", n)
			break
		}
		if a.Offset > len(line) || a.Offset < len(line) && !utf8.RuneStart(line[a.Offset]) {
			return "", contract.ErrInvalidRequest
		}
		part := clipUTF8(line[a.Offset:], pageBytes-out.Len())
		fmt.Fprintf(&out, "%d | %s\n", n, part)
		if len(part)+a.Offset < len(line) {
			fmt.Fprintf(&out, "继续读取 start=%d offset=%d", n, len(part)+a.Offset)
			break
		}
		a.Offset = 0
		n++
	}
	return out.String(), nil
}

const pageBytes = 9 << 10

func (c *codingCall) search(a codingArgs) (string, error) {
	root, err := openDirectory(c.grant.root, a.Path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var out strings.Builder
	hits, skipped := 0, 0
	emit := func(line string) error {
		if hits >= a.Offset {
			if hits-a.Offset >= a.Limit || out.Len() >= pageBytes {
				fmt.Fprintf(&out, "继续查询 offset=%d\n", hits)
				return fs.SkipAll
			}
			out.WriteString(line + "\n")
		}
		hits++
		return nil
	}
	// 每层分批读取并累计目录项开销，避免对无界目录直接 ReadDir(-1)。
	var walk func(*os.Root, string) error
	walk = func(dir *os.Root, base string) error {
		file, err := dir.Open(".")
		if err != nil {
			return err
		}
		defer file.Close()
		var names []string
		for {
			if err := c.ctx.Err(); err != nil {
				return err
			}
			items, err := file.ReadDir(128)
			for _, item := range items {
				size := uint64(len(item.Name()) + 64)
				if size > c.req.Limits.MaxScanBytes-c.grant.scanned.Load() {
					return contract.ErrReadLimit
				}
				c.grant.scanned.Add(size)
				if visiblePath(path.Join(base, item.Name())) {
					names = append(names, item.Name())
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if err := c.ctx.Err(); err != nil {
				return err
			}
			rel := path.Join(base, name)
			info, err := dir.Lstat(name)
			if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
				skipped++
				continue
			}
			switch {
			case c.req.Tool == "list":
				if info.IsDir() {
					rel += "/"
				}
				err = emit(rel)
			case info.IsDir():
				sub, openErr := openDirectory(dir, name)
				if openErr != nil {
					skipped++
					continue
				}
				err = walk(sub, rel)
				sub.Close()
			case c.req.Tool == "glob":
				candidate := name
				if strings.Contains(a.Pattern, "/") {
					candidate = strings.TrimPrefix(rel, a.Path+"/")
				}
				if match, _ := path.Match(a.Pattern, candidate); match {
					err = emit(rel)
				}
			default:
				var data []byte
				data, _, err = c.load(dir, name)
				if err != nil {
					if errors.Is(err, contract.ErrReadLimit) || c.ctx.Err() != nil {
						return err
					}
					skipped++
					continue
				}
				if !isText(data) {
					skipped++
					continue
				}
				n := 0
				for line := range strings.SplitSeq(string(data), "\n") {
					n++
					if strings.Contains(line, a.Pattern) {
						part := clipUTF8(line, 1024)
						if len(part) < len(line) {
							part += "…（用 read 查看整行）"
						}
						if err := emit(fmt.Sprintf("%s:%d: %s", rel, n, part)); err != nil {
							return err
						}
					}
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	err = walk(root, a.Path)
	if errors.Is(err, fs.SkipAll) {
		err = nil
	}
	if skipped > 0 {
		fmt.Fprintf(&out, "跳过 %d 个不可读、非文本或特殊条目\n", skipped)
	}
	if errors.Is(err, contract.ErrReadLimit) {
		out.WriteString("扫描预算已达上限，仅返回部分结果，请缩小目录范围。")
	}
	if out.Len() == 0 && err == nil {
		return "无结果", nil
	}
	return out.String(), err
}

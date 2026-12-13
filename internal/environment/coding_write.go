package environment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/shubolab/superagent/internal/contract"
)

var errChanged = errors.New("文件版本已变化，请重新读取后再修改")

func describeLines(out *strings.Builder, mark, text string) {
	// 保留换行、尾空格和控制字符的可见表示，便于核对即将落盘的精确文本。
	for line := range strings.SplitAfterSeq(text, "\n") {
		if line != "" {
			fmt.Fprintf(out, "%s %s\n", mark, strconv.Quote(line))
		}
	}
}

func (c *codingCall) change(a codingArgs) (string, error) {
	parent, name := path.Dir(a.Path), path.Base(a.Path)
	dir, err := openDirectory(c.grant.root, parent)
	if err != nil {
		return "", err
	}
	defer dir.Close()

	create := c.req.Tool == "create"
	var original os.FileInfo
	var detail strings.Builder
	fmt.Fprintf(&detail, "%q\n", a.Path)
	content := a.Content
	if create {
		if _, err := dir.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return "", os.ErrExist
		}
		describeLines(&detail, "+", content)
	} else {
		data, info, err := c.load(dir, name)
		if err != nil {
			return "", err
		}
		if contract.HashBytes(data) != a.SHA256 {
			return "", errChanged
		}
		if !isText(data) {
			return "", errors.New("仅支持 UTF-8 文本")
		}
		original = info
		content = string(data)
		for _, h := range a.Edits {
			i := strings.Index(content, h.Old)
			if i < 0 || strings.LastIndex(content, h.Old) != i {
				return "", errors.New("待替换内容不存在或不唯一")
			}
			line := strings.Count(content[:i], "\n") + 1
			fmt.Fprintf(&detail, "@@ 第 %d 行 @@\n", line)
			if c.workspace.cfg.Preview && c.workspace.cfg.Approve != nil && len(a.Edits) == 1 {
				if lines := editApprovalLines(content, i, line, h); lines != nil {
					previous := c.ctx
					c.ctx = context.WithValue(previous, editApprovalKey{}, lines)
					defer func() { c.ctx = previous }()
				}
			}
			describeLines(&detail, "-", h.Old)
			describeLines(&detail, "+", h.New)
			content = content[:i] + h.New + content[i+len(h.Old):]
		}
		if content == string(data) {
			return "内容没有变化", nil
		}
	}
	if uint64(len(content)) > c.req.Limits.MaxScanBytes/2 {
		return "", errors.New("目标内容过大，无法在扫描预算内核对版本")
	}
	if err := c.requireApproval(detail.String()); err != nil {
		return "", err
	}
	// 审批后再等目录锁，等待期间不占用运行器的发布锁，取消和续租仍能进行。
	lock, err := dir.Open(".")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := lockDirectory(c.ctx, lock); err != nil {
		return "", err
	}
	err = c.publish(func() error {
		// 等待期间路径可能已被替换，重新核对父目录和目标文件。
		current, err := openDirectory(c.grant.root, parent)
		if err != nil {
			return err
		}
		defer current.Close()
		before, err := dir.Stat(".")
		if err != nil {
			return err
		}
		after, err := current.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			return errChanged
		}
		return c.install(current, lock, name, a.SHA256, original, []byte(content))
	})
	if err != nil {
		return "", err
	}
	summary := fmt.Sprintf("写入 %s · sha256=%s", a.Path, contract.HashBytes([]byte(content)))
	if detail.Len() < pageBytes {
		summary += "\n" + detail.String()
	} else {
		summary += "\n完整修改见工具参数。"
	}
	return summary, nil
}

func (c *codingCall) install(dir *os.Root, lock *os.File, name, hash string, original os.FileInfo, data []byte) error {
	tmp := ".superagent-" + rand.Text()
	file, err := dir.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, err = file.Write(data)
	if err == nil && original != nil {
		err = file.Chmod(original.Mode().Perm())
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if original != nil {
		content, info, err := c.load(dir, name)
		if err != nil {
			return err
		}
		if !os.SameFile(original, info) || info.Mode() != original.Mode() || contract.HashBytes(content) != hash {
			return errChanged
		}
	}
	if err = c.ctx.Err(); err != nil {
		return err
	}
	if original == nil {
		// link 只在目标不存在时创建可见文件，避免覆盖审批期间出现的同名文件。
		err = dir.Link(tmp, name)
	} else {
		err = dir.Rename(tmp, name)
	}
	if err != nil {
		return err
	}
	if err = lock.Sync(); err != nil {
		return fmt.Errorf("已写入，目录同步失败，请核对文件内容：%w", err)
	}
	return nil
}

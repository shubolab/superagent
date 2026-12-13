package environment

import (
	"bytes"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/shubolab/superagent/internal/contract"
)

type toolDefinition struct {
	description, required, optional string
	write, command                  bool
}

var codingTools = map[contract.ToolRef]toolDefinition{
	"read":       {"按行读取 UTF-8 文件并返回 SHA-256。start 从 1 开始，limit 最大 400；长行用 offset 按字节继续。", "path", "start limit offset", false, false},
	"list":       {"列出目录的直接子项，根目录用 .。offset 跳过已读条数。", "path", "offset limit", false, false},
	"glob":       {"递归匹配文件名或相对于目录的路径。使用 Go path.Match 通配符。", "path pattern", "offset limit", false, false},
	"grep":       {"递归搜索 UTF-8 文本的字面内容，按文件和行返回。", "path pattern", "offset limit", false, false},
	"create":     {"审批后在已有目录中创建一个新文件，不覆盖现有文件。", "path content", "", true, false},
	"edit":       {"在 read 返回的 sha256 版本上替换唯一匹配的 old 文本。new 可为空。", "path sha256 old new", "", true, false},
	"patch":      {"在 read 返回的 sha256 版本上按顺序执行多次唯一文本替换，全部匹配后一次写入。每个文件单独调用。", "path sha256 edits", "", true, false},
	"command":    {"在工作区根以本机权限运行经用户批准的程序和参数。argv 为数组，不自动经过 shell。", "argv", "", true, true},
	"git_status": {"审批后查看当前工作区的 Git 状态。", "", "", true, true},
	"git_diff":   {"审批后查看 Git 未暂存的差异，可指定单个相对路径。", "", "path", true, true},
}

func (d toolDefinition) schema() json.RawMessage {
	fields := map[string]any{}
	for _, k := range strings.Fields(d.required + " " + d.optional) {
		switch k {
		case "limit", "start", "offset":
			minimum := 1
			if k == "offset" {
				minimum = 0
			}
			prop := map[string]any{"type": "integer", "minimum": minimum}
			if k == "limit" {
				prop["maximum"] = 400
			}
			fields[k] = prop
		case "argv":
			fields[k] = map[string]any{"type": "array", "minItems": 1, "items": map[string]string{"type": "string"}}
		case "edits":
			fields[k] = map[string]any{"type": "array", "minItems": 1, "items": (toolDefinition{required: "old new"}).schema()}
		default:
			fields[k] = map[string]string{"type": "string"}
		}
	}
	raw, _ := json.Marshal(map[string]any{"type": "object", "additionalProperties": false, "properties": fields, "required": strings.Fields(d.required)})
	return raw
}

type replacement struct{ Old, New string }
type codingArgs struct {
	Path, Pattern, SHA256, Old, New, Content string
	Start, Limit, Offset                     int
	Edits                                    []replacement
	Argv                                     []string
}

func checkKeys(raw json.RawMessage, d toolDefinition) error {
	// encoding/json 默认允许大小写变体、重复字段和 null，工具只接受声明过的精确字段。
	dec := json.NewDecoder(bytes.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return contract.ErrInvalidRequest
	}
	required := strings.Fields(d.required)
	optional := strings.Fields(d.optional)
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !(slices.Contains(required, key) || slices.Contains(optional, key)) {
			return contract.ErrInvalidRequest
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil || string(value) == "null" {
			return contract.ErrInvalidRequest
		}
		if key == "argv" {
			var values []*string
			if json.Unmarshal(value, &values) != nil || slices.Contains(values, nil) {
				return contract.ErrInvalidRequest
			}
		}
	}
	for _, name := range required {
		if !seen[name] {
			return contract.ErrInvalidRequest
		}
	}
	return nil
}

func parseCoding(tool contract.ToolRef, raw json.RawMessage) (codingArgs, error) {
	a := codingArgs{Path: ".", Start: 1, Limit: 100}
	d, ok := codingTools[tool]
	invalid := contract.ErrInvalidRequest
	if !ok || checkKeys(raw, d) != nil || json.Unmarshal(raw, &a) != nil || a.Start <= 0 || a.Limit <= 0 || a.Limit > 400 || a.Offset < 0 ||
		!visiblePath(a.Path) {
		return a, invalid
	}
	switch tool {
	case "command":
		if len(a.Argv) == 0 || a.Argv[0] == "" || slices.ContainsFunc(a.Argv, func(v string) bool { return strings.ContainsRune(v, 0) }) {
			return a, invalid
		}
	case "git_status", "git_diff":
		a.Argv = []string{"git", "--no-pager", "--no-optional-locks", "--literal-pathspecs", "-c", "core.fsmonitor=false"}
		if tool == "git_status" {
			a.Argv = append(a.Argv, "status", "--short", "--", ".")
		} else {
			a.Argv = append(a.Argv, "diff", "--no-ext-diff", "--no-textconv", "--", a.Path)
		}
	case "glob", "grep":
		if a.Pattern == "" {
			return a, invalid
		}
		if _, err := path.Match(a.Pattern, ""); tool == "glob" && err != nil {
			return a, invalid
		}
	case "read", "create", "edit", "patch":
		if a.Path == "." || strings.ContainsRune(a.Content, 0) {
			return a, invalid
		}
		if tool == "edit" {
			a.Edits = []replacement{{a.Old, a.New}}
		}
		if tool == "patch" {
			var v struct{ Edits []json.RawMessage }
			if json.Unmarshal(raw, &v) != nil {
				return a, invalid
			}
			for _, h := range v.Edits {
				if checkKeys(h, toolDefinition{required: "old new"}) != nil {
					return a, invalid
				}
			}
		}
		if tool == "edit" || tool == "patch" {
			if !contract.ValidContentHash(a.SHA256) || len(a.Edits) == 0 {
				return a, invalid
			}
			for _, h := range a.Edits {
				if h.Old == "" || strings.ContainsRune(h.New, 0) {
					return a, invalid
				}
			}
		}
	}
	return a, nil
}

func visiblePath(name string) bool {
	if name == "." {
		return true
	}
	if !contract.ValidManagedPath(name) || strings.ContainsRune(name, 0) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

package tui

import (
	"strings"
	"testing"

	"github.com/rivo/uniseg"
	sdk "github.com/shubolab/superagent"
)

func TestApprovalShowsPlanWithoutPrematureExecution(t *testing.T) {
	reply := make(chan bool, 1)
	op := &operation{id: "one", input: "check versions", preview: []activityEntry{
		{text: []byte("I will check versions")},
		{tool: sdk.ToolEvent{CallID: "a", Tool: "command", Target: "first --version"}},
		{tool: sdk.ToolEvent{CallID: "b", Tool: "command", Target: "second --version"}, pending: true},
	}}
	a := &app{views: []*view{{op: op}}, approvals: []Approval{{RunID: "one", Tool: "command", Reply: reply,
		Commands: []string{"first --version", "second --version"}, Selected: []bool{true, true}}}}
	frame := a.frame(24, 80)
	if strings.Contains(frame, "执行中") || strings.Contains(frame, "待执行") || strings.Count(frame, "first --version") != 1 || !strings.Contains(frame, "I will check versions") {
		t.Fatalf("premature or duplicate tool status: %q", frame)
	}
	p := a.pendingApproval()
	a.key(keyEvent{kind: moveDown})
	a.key(keyEvent{kind: insert, text: " ", pasted: true})
	if !p.Selected[1] {
		t.Fatal("pasted space changed the command selection")
	}
	a.key(keyEvent{kind: insert, text: " "})
	if frame = a.frame(24, 80); !strings.Contains(frame, "❯ [ ] second --version") || strings.Contains(frame, "本会话允许") {
		t.Fatalf("incorrect batch choices: %s", frame)
	}
	a.key(keyEvent{kind: submit})
	if !<-reply || !p.Selected[0] || p.Selected[1] {
		t.Fatal("the checked command was not approved on its own")
	}
}

func TestApprovalDoesNotJumpOverLongCommand(t *testing.T) {
	reply := make(chan bool, 1)
	a := &app{approvals: []Approval{{Tool: "command", Reply: reply,
		Commands: []string{strings.Repeat("very-long-argument ", 200), "last"}, Selected: []bool{true, true}}}}
	a.frame(12, 60)
	a.key(keyEvent{kind: moveDown})
	a.frame(12, 60)
	for _, key := range []keyEvent{{kind: insert, text: "1"}, {kind: insert, text: "2"}, {kind: submit}} {
		p := a.pendingApproval()
		top := p.top
		a.key(key)
		a.frame(12, 60)
		if len(reply) != 0 || a.pendingApproval() == nil || p.top <= top || p.top > top+p.height || p.shown || p.choice != 0 {
			t.Fatal("an unread page was skipped or decided")
		}
	}
	a.key(keyEvent{kind: cancelRun})
	if len(reply) != 1 || <-reply {
		t.Fatal("Escape should reject even with pages remaining")
	}
}

func TestApprovalNumberAndArrowChoicesIgnorePastes(t *testing.T) {
	for _, tc := range []struct {
		tool            sdk.ToolRef
		key             keyEvent
		allow, remember bool
	}{
		{"command", keyEvent{kind: submit}, true, false},
		{"git_status", keyEvent{kind: insert, text: "1"}, true, false},
		{"command", keyEvent{kind: insert, text: "2"}, true, true},
		{"edit", keyEvent{kind: moveDown}, true, true},
		{"create", keyEvent{kind: insert, text: "3"}, false, false},
		{"patch", keyEvent{kind: moveUp}, false, false},
		{"git_diff", keyEvent{kind: cancelRun}, false, false},
	} {
		reply := make(chan bool, 1)
		v := &view{op: &operation{id: "run"}}
		p := Approval{RunID: "run", Tool: tc.tool, Reply: reply, Detail: "exact command or diff"}
		a := &app{views: []*view{v}, approvals: []Approval{p}}
		if frame := a.frame(28, 100); !strings.Contains(frame, "❯ 1. 是") || !strings.Contains(frame, "3. 否") {
			t.Fatalf("missing one-time default: %s", frame)
		}
		for _, text := range []string{"1", "2", "3", "1\r", "2\n"} {
			a.key(keyEvent{kind: insert, text: text, pasted: true})
			if a.pendingApproval() == nil || len(reply) != 0 {
				t.Fatalf("paste decided an approval: %q", text)
			}
		}
		a.key(tc.key)
		if tc.key.kind == moveDown || tc.key.kind == moveUp {
			a.frame(28, 100)
			a.key(keyEvent{kind: submit})
		}
		if len(reply) != 1 || <-reply != tc.allow {
			t.Fatalf("unexpected choice: %+v", tc)
		}
		remembered := v.allowedCommands[p.commandKey()]
		if p.editsFile() {
			remembered = v.permission == acceptEdits
		}
		if remembered != tc.remember {
			t.Fatalf("unexpected session permission: %+v", tc)
		}
	}
}

func TestApprovalResizeRequiresReadingRewrappedArguments(t *testing.T) {
	reply := make(chan bool, 1)
	a := &app{approvals: []Approval{{Tool: "command", Reply: reply, Detail: strings.Repeat("argument ", 120) + "last"}}}
	p := a.pendingApproval()
	a.frame(12, 28)
	a.key(keyEvent{kind: pageDown})
	a.frame(12, 28)
	a.frame(12, 55)
	if p.top != 0 || p.shown {
		t.Fatal("rewrapping skipped unread arguments")
	}
	for !p.shown {
		top := p.top
		a.key(keyEvent{kind: pageDown})
		frame := a.frame(12, 55)
		if p.top <= top || p.top > top+p.height || p.shown && !strings.Contains(frame, "last") {
			t.Fatalf("invalid page: %s", frame)
		}
	}
	a.key(keyEvent{kind: submit})
	if !<-reply {
		t.Fatal("command still blocked after viewing the last page")
	}
}

func TestApprovalKeepsAllChoicesVisibleAtMinimumSize(t *testing.T) {
	for _, tool := range []sdk.ToolRef{"command", "create"} {
		for _, size := range [][2]int{{8, 22}, {9, 24}, {15, 35}, {16, 34}, {28, 100}} {
			rows, width := size[0], size[1]
			a := &app{approvals: []Approval{{Tool: tool, Detail: "test"}}}
			var lines []string
			a.renderApproval(rows, width, func(parts ...segment) {
				remaining := width
				var line string
				for _, part := range parts {
					text := fitCells(part.text, remaining)
					line += text
					remaining -= uniseg.StringWidth(text)
				}
				lines = append(lines, strings.TrimSpace(line))
			})
			text := strings.Join(lines, "")
			if len(lines) != rows-1 || a.pendingApproval().height == 0 {
				t.Fatalf("approval does not fit %dx%d: %q", width, rows, lines)
			}
			for _, label := range a.pendingApproval().options() {
				if !strings.Contains(text, label) {
					t.Fatalf("clipped %q at %dx%d: %q", label, width, rows, lines)
				}
			}
		}
	}
}

func TestApprovalCommandMemoryScope(t *testing.T) {
	v := &view{op: &operation{id: "first"}}
	a := &app{views: []*view{v, {op: &operation{id: "other"}}}}
	reply := make(chan bool, 1)
	p := Approval{RunID: "first", Tool: "command", Workspace: "project", Detail: "go test ./...", Reply: reply}
	a.requestApproval(p)
	a.frame(28, 100)
	a.key(keyEvent{kind: insert, text: "2"})
	if len(reply) != 1 || !<-reply {
		t.Fatal("the original command was not approved")
	}
	v.op = &operation{id: "later"}
	p.RunID = "later"
	a.requestApproval(p)
	if len(reply) != 1 || !<-reply || a.pendingApproval() != nil {
		t.Fatal("the same command in a later run asked again")
	}
	other, workspace, command, tool, batch := p, p, p, p, p
	other.RunID = "other"
	workspace.Workspace = "different"
	command.Detail += " -v"
	tool.Tool = "git_status"
	batch.Commands = []string{p.Detail, "go version"}
	batch.Selected = []bool{true, true}
	for _, changed := range []Approval{other, workspace, command, tool, batch} {
		a.requestApproval(changed)
		if a.pendingApproval() == nil || len(reply) != 0 {
			t.Fatalf("remembered command applied outside its scope: %+v", changed)
		}
		a.key(keyEvent{kind: cancelRun})
		if <-reply {
			t.Fatal("escape granted a command")
		}
	}
}

func TestApprovalLongEditEnterAdvancesWithoutChoosing(t *testing.T) {
	reply := make(chan bool, 1)
	op := &operation{id: "one"}
	v := &view{op: op, title: "开发购物车项目并且在项目中排查购物车合计计算错误问题"}
	a := &app{views: []*view{v}, approvals: []Approval{{RunID: op.id, Tool: "edit", Workspace: "project", Reply: reply, Detail: "totals.go\nraw change", EditLines: []string{"@@ 第 7 行 @@", "  for _, price := range prices {", "- total = price", "+ total += price", "  }", strings.Repeat("context ", 120), "  last"}}}}
	p := a.pendingApproval()
	frame := a.frame(24, 60)
	if !strings.Contains(frame, "开发购物车项目并且在项…") || strings.Contains(frame, "raw change") || !strings.Contains(frame, "+ total += price") || !strings.Contains(frame, "totals.go") || !strings.Contains(frame, "project") || p.shown {
		t.Fatalf("wrong diff or title: %s", frame)
	}
	a.key(keyEvent{kind: insert, text: "2"})
	frame = a.frame(24, 60)
	for !p.shown {
		top := p.top
		a.key(keyEvent{kind: submit})
		frame = a.frame(24, 60)
		if p.top <= top || p.top > top+p.height {
			t.Fatal("Enter did not present the next page")
		}
	}
	if len(reply) != 0 || a.pendingApproval() == nil || !strings.Contains(frame, "last") || p.choice != 0 {
		t.Fatal("reading pages changed the approval decision")
	}
	a.key(keyEvent{kind: submit})
	if len(reply) != 1 || !<-reply || v.permission != manual {
		t.Fatal("final Enter should only allow this edit")
	}
}

func TestApprovalBatchMatchesExactToolAndCommand(t *testing.T) {
	v := &view{op: &operation{id: "one"}}
	a := &app{views: []*view{v}}
	reply := make(chan bool, 1)
	single := Approval{RunID: "one", Workspace: "project", Tool: "command", Detail: "go test ./...\n工作目录 project\n安全提示", Reply: reply}
	a.rememberApproval(&single)
	batch := Approval{RunID: "one", Workspace: "project", Tool: "command", Reply: reply,
		Commands:     []string{"go test ./...", "go test ./... -v", "go test ./...", "go test ./..."},
		CommandTools: []sdk.ToolRef{"command", "command", "command", "git_diff"},
		Selected:     []bool{true, true, true, true}}
	a.requestApproval(batch)
	frame := a.frame(24, 80)
	if strings.Count(frame, "go test ./...") != 2 || !strings.Contains(frame, "go test ./... -v") || !strings.Contains(frame, "已授权的 2 条") {
		t.Fatalf("wrong batch: %s", frame)
	}
	a.key(keyEvent{kind: moveDown})
	a.key(keyEvent{kind: insert, text: " "})
	a.frame(24, 80)
	a.key(keyEvent{kind: submit})
	if len(reply) != 1 || !<-reply || !batch.Selected[0] || !batch.Selected[1] || !batch.Selected[2] || batch.Selected[3] {
		t.Fatalf("mixed batch lost command order: %v", batch.Selected)
	}
	batch.Selected[3] = true
	a.requestApproval(batch)
	a.key(keyEvent{kind: cancelRun})
	if len(reply) != 1 || <-reply {
		t.Fatal("Esc should reject the entire batch")
	}
	batch.Commands[1] = "go test ./..."
	batch.CommandTools[3] = "command"
	a.requestApproval(batch)
	if len(reply) != 1 || !<-reply || a.pendingApproval() != nil {
		t.Fatal("batch of exact matches asked again")
	}
	batch.Workspace = "another"
	a.requestApproval(batch)
	if p := a.pendingApproval(); p == nil || len(p.Commands) != 4 || len(reply) > 0 {
		t.Fatal("commands remembered outside their project")
	}
}

package tui

import (
	"strings"
	"testing"

	sdk "github.com/shubolab/superagent"
)

func TestBypassExplicitConfirmation(t *testing.T) {
	a := codingScreen()
	v := a.views[0]
	feedInput(t, a, "/bypass\r")
	prompt := a.frame(24, 80)
	for _, want := range []string{"开启 Bypass", "/repo", "命令没有沙箱", "输出可能发送给模型", "Y 开启"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("missing %q: %s", want, prompt)
		}
	}
	feedInput(t, a, "\x1b[200~y\x1b[201~\r")
	if a.confirmBypass || v.permission != manual || v.op != nil {
		t.Fatal("paste or default Enter enabled bypass")
	}
	feedInput(t, a, "/bypass\r")
	a.frame(8, 22)
	feedInput(t, a, "y")
	if v.permission != manual || !a.confirmBypass {
		t.Fatal("hidden warning granted consent")
	}
	a.frame(24, 80)
	feedInput(t, a, "y")
	if v.permission != bypass || a.confirmBypass || !strings.Contains(a.frame(24, 80), "Bypass") {
		t.Fatal("bypass missing")
	}
	feedInput(t, a, "!echo ok")
	if !strings.Contains(a.frame(24, 80), "Enter 直接执行") || !strings.Contains(a.frame(10, 22), "Bypass") {
		t.Fatal("missing direct-execution indicator")
	}
	feedInput(t, a, "\x15/bypass\r")
	if v.permission != manual || a.confirmBypass {
		t.Fatal("second /bypass did not return to manual")
	}
	feedInput(t, a, "\x1b[Z\x1b[Z\x1b[Z")
	if v.permission != manual || a.confirmBypass {
		t.Fatal("ordinary mode cycling activated Bypass")
	}
	feedInput(t, a, "/bypass\r")
	a.frame(24, 80)
	feedInput(t, a, "Y/clear\r")
	if a.views[a.selected].permission != manual {
		t.Fatal("new session inherited authorization")
	}
}

func TestBypassDuringApproval(t *testing.T) {
	a := codingScreen()
	v := a.views[0]
	v.op = &operation{id: "a", waiting: true}
	reply := make(chan bool, 1)
	p := Approval{RunID: "a", Tool: "command", Workspace: "/repo", Reply: reply, Commands: []string{"first", "second"}, Selected: []bool{true, true}}
	a.requestApproval(p)
	a.frame(24, 100)
	feedInput(t, a, "\x1b[B ")
	a.frame(24, 100)
	feedInput(t, a, "\x1b[Z")
	if !strings.Contains(a.frame(24, 100), "同时允许当前操作") {
		t.Fatal("no warning for pending batch")
	}
	feedInput(t, a, "\x1b")
	if v.permission != manual || len(reply) != 0 || a.pendingApproval() == nil {
		t.Fatal("cancelling the mode prompt decided the batch")
	}
	a.frame(24, 100)
	feedInput(t, a, "\x1b[Z")
	a.frame(24, 100)
	// 极小的窗口会重置审批的已读状态，再次放大后应回到原审批框。
	a.frame(6, 16)
	if frame := a.frame(24, 100); a.confirmBypass || !strings.Contains(frame, "执行勾选的 1 条命令") {
		t.Fatal("resize lost the pending approval or its selection")
	}
	feedInput(t, a, "y")
	if len(reply) != 0 || v.permission != manual {
		t.Fatal("resized approval accepted stale confirmation")
	}
	feedInput(t, a, "\x1b[Z")
	a.frame(24, 100)
	feedInput(t, a, "y")
	if v.permission != bypass || len(reply) != 1 || !<-reply || !p.Selected[0] || p.Selected[1] {
		t.Fatal("mode changed batch selection")
	}
	// 免审批不能放行不属于当前运行的请求。
	a.requestApproval(Approval{RunID: "other", Tool: "command", Reply: reply})
	if len(reply) != 1 || <-reply {
		t.Fatal("wrong run approved")
	}
	feedInput(t, a, "\x1b[Z")
	if v.permission != manual {
		t.Fatal("Shift+Tab did not restore manual approvals")
	}
}

func TestBypassPendingRequestCancelled(t *testing.T) {
	a := codingScreen()
	v := a.views[0]
	v.op = &operation{id: "a", waiting: true}
	a.views = append(a.views, &view{ready: true, op: &operation{id: "b", waiting: true}})
	replies := make(chan bool, 2)
	done := make(chan struct{})
	a.requestApproval(Approval{Tool: "edit", RunID: "a", Reply: replies, Done: done})
	a.requestApproval(Approval{Tool: "command", RunID: "b", Reply: replies})
	a.frame(24, 80)
	feedInput(t, a, "\x1b[Z")
	a.frame(24, 80)
	close(done)
	feedInput(t, a, "y")
	if v.permission != manual || len(replies) != 0 || a.pendingApproval().RunID != "b" {
		t.Fatal("expired request granted permission")
	}
	a.frame(24, 80)
	feedInput(t, a, "\x1b[Z")
	if a.confirmBypass {
		t.Fatal("background approval could switch modes")
	}
}

func TestBypassNeedsCoding(t *testing.T) {
	a := &app{views: []*view{{ready: true}}, cfg: Config{Workspace: "/repo", Request: sdk.StartRequest{Tools: []sdk.ToolRef{"search"}}}}
	feedInput(t, a, "/bypass\r")
	if a.confirmBypass || a.views[0].permission != manual || !strings.Contains(a.frame(24, 80), "-coding") {
		t.Fatal("read-only terminal enabled Bypass")
	}
}

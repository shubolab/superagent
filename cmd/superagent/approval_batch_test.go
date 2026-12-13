//go:build darwin || linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodingCommandBatchApproval(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	cli := s.startPair("", []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", s.workspace})
	cli.ready()
	cli.send("batch\r")
	call := s.wire.next("batch")
	files := []string{"first.log", "second.log", "third.log", "fourth.log"}
	var contents [4]string
	checkFiles := func() {
		t.Helper()
		for i, name := range files {
			got, err := os.ReadFile(filepath.Join(s.workspace, name))
			if contents[i] == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("%s should not exist: %q, %v", name, got, err)
				}
			} else if err != nil || string(got) != contents[i] {
				t.Fatalf("%s: got %q, %v, want %q", name, got, err, contents[i])
			}
		}
	}
	batch := func(keys string, allow [4]bool, remembered bool) {
		t.Helper()
		offset := len(call.request.results())
		body := wireStart
		for i, name := range files {
			input, err := json.Marshal(map[string][]string{"argv": {"sh", "-c", "printf x >> " + name}})
			must(t, err)
			body += wireEvent("content_block_start", map[string]any{"index": i, "content_block": map[string]any{
				"type": "tool_use", "id": fmt.Sprintf("use_%d", offset+i), "name": "command", "input": map[string]any{},
			}}) + wireEvent("content_block_delta", map[string]any{"index": i, "delta": map[string]any{
				"type": "input_json_delta", "partial_json": string(input),
			}}) + wireBlockEnd(i)
		}
		// 前一批移动光标和切换勾选时也会渲染相同命令，只匹配本次回复之后的新帧。
		cli.mu.Lock()
		cli.next = len(cli.frames)
		cli.mu.Unlock()
		call.reply <- wireReply{prefix: body + wireFinish("tool_use")}
		if remembered {
			frame := cli.expect("3 条命令", "已授权的 1 条", "❯ 1. 是", "2. 否", files[0], files[2], files[3])
			if strings.Contains(frame, "[x] sh -c \"printf x >> "+files[1]) {
				t.Fatal("remembered command was presented again")
			}
		} else {
			cli.expect(append([]string{"4 条命令", "❯ 1. 是", "2. 否"}, files...)...)
		}
		checkFiles()
		cli.send(keys)
		call = s.wire.next("batch")
		results := call.request.results()
		if len(results) != offset+len(files) {
			t.Fatalf("expected four new command results, got %+v", results)
		}
		for i, result := range results[offset:] {
			want := "approval_denied"
			if allow[i] {
				want = "exit=0"
				contents[i] += "x"
			}
			if result.ToolUseID != fmt.Sprintf("use_%d", offset+i) || result.IsError == allow[i] || !strings.Contains(result.Content, want) {
				t.Fatalf("%s: got %+v, want %s", files[i], result, want)
			}
		}
		checkFiles()
	}

	// 同一轮连续请求相同命令，每批都要重新审批，已允许的命令也不能自动执行。
	batch("\x1b[B \r", [4]bool{true, false, true, true}, false)
	batch("\x1b", [4]bool{}, false)
	batch("1", [4]bool{true, true, true, true}, false)
	// 先为第二条单独授权。混合批次中的下一条可见命令应对应原始第三项。
	var result wireBlock
	call, result = codingStep(t, s, cli, call, "command", map[string]any{"argv": []string{"sh", "-c", "printf x >> " + files[1]}}, func() {
		cli.expect("本会话允许完全相同的命令", files[1])
		cli.send("2")
	})
	if result.IsError {
		t.Fatalf("single command failed: %+v", result)
	}
	contents[1] += "x"
	batch("\x1b[B \r", [4]bool{true, true, false, true}, true)
	batch("\x1b", [4]bool{}, true)
	call.answer("batch complete")
	cli.expect("batch complete")
	cli.stop(false)
}

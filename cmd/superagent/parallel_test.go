//go:build darwin || linux

package main

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/environment"
)

func TestParallelCapacity(t *testing.T) {
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "fixture")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	reads := environment.DefaultReadOptions()
	for _, n := range []int{1, 2, 3, 4, 17, math.MaxInt} {
		for _, coding := range []bool{false, true} {
			args := []string{"-parallel", strconv.Itoa(n), "-model", "fixture", "-workspace", t.TempDir(), "-state-dir", t.TempDir()}
			if coding {
				args = append(args, "-coding")
			}
			err := runCommand(t.Context(), args, func(_ context.Context, a terminalAssembly) error {
				policy := a.mesh.LocalRunners[localRunner].Scheduling
				if policy.MaxActiveRuns != n || policy.MaxQueuedRuns != max(2, n) || policy.MaxQueueWait != 30*time.Second {
					t.Fatalf("parallel %d: %+v", n, policy)
				}
				env := a.terminal.Request.Environment
				caps, err := a.mesh.LocalEnvironments[env.Ref].(sdk.EnvironmentReadDescriptor).DescribeRead(t.Context(), env.Workspace)
				if err != nil || caps.MaxConcurrentReads != reads.MaxConcurrentReads || caps.MaxQueuedReads != reads.MaxQueuedReads {
					t.Fatalf("parallel %d changed read capacity: %+v %v", n, caps, err)
				}
				_, err = sdk.NewMesh(a.mesh)
				return err
			})
			must(t, err)
		}
	}
}

// 同时挂起四条未回复的真实 HTTP 请求，消除靠执行时长猜测并行度的误差。
func TestParallelSessions(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	config := filepath.Join(s.root, "parallel.yaml")
	must(t, os.WriteFile(config, []byte("parallel: 4\n"), 0600))
	args := []string{"-model", "loopback-search", "-config", config, "-state-dir", s.state, "-coding", "-workspace", s.workspace}
	for _, id := range []string{"甲", "乙", "丙", "丁", "戊", "己", "庚", "辛", "壬"} {
		args = append(args, "-session", id)
	}
	cli := s.startArgs("", args)
	cli.expect("[甲]    乙    丙    丁    戊    己    庚    辛    壬\r\n")
	cli.send("first-a\r")
	first := s.wire.next("first-a")
	cli.expect("[甲 · 运行中]")
	cli.send("next-a\r")
	cli.expect("待发送 1/1 · next-a")
	cli.send("\x1b\tfirst-b\r")
	s.wire.next("first-b")
	cli.send("\x1b\tfirst-c\r")
	third := s.wire.next("first-c")
	cli.send("\x1b\tfirst-d\r")
	fourth := s.wire.next("first-d")
	cli.expect("甲 · 运行中", "乙 · 运行中", "丙 · 运行中", "[丁 · 运行中]")
	cli.send("\x1b\tfirst-e\r")
	cli.expect("[戊 · 排队中]")
	cli.send("\x1b\twithdraw-f\r")
	cli.expect("[己 · 排队中]")
	cli.send("\x1b\twithdraw-g\r")
	cli.expect("[庚 · 排队中]")
	cli.send("\x1b\twithdraw-h\r")
	cli.expect("[辛 · 排队中]")
	cli.send("\x1b\ttoo-many\r")
	cli.expect("[壬 · 队列已满]", "❯ too-many")
	s.wire.count("", 4)

	// 用选择器回到等待中的会话。取消后输入必须还原，且不能派发模型请求。
	cli.send("\x15")
	for _, item := range []struct{ id, draft string }{{"己", "withdraw-f"}, {"庚", "withdraw-g"}, {"辛", "withdraw-h"}} {
		cli.send("/resume\r" + item.id)
		cli.expect("恢复会话", "❯ "+item.id)
		cli.send("\r\x03")
		cli.expect("["+item.id+" · 等待已取消]", "❯ "+item.draft)
		cli.send("\x15")
	}
	cli.send("\x1b\t\x1b\t\x1b\t")
	cli.expect("[乙 · 运行中]")
	cli.send("\x03")
	fifth := s.wire.next("first-e")
	checkHistory(t, fifth.request, "first-e")
	cli.expect("[乙 · 已取消]", "戊 · 运行中", "丙 · 运行中", "丁 · 运行中")
	first.answer("answer-a")
	second := s.wire.next("next-a")
	checkHistory(t, second.request, "first-a", "answer-a", "next-a")
	fifth.answer("answer-e")
	fourth.answer("answer-d")
	third.answer("answer-c")
	second.answer("second-a")
	cli.expect("甲 · 已完成", "丙 · 已完成", "丁 · 已完成", "戊 · 已完成")
	for _, id := range []string{"c", "d", "e"} {
		cli.send("\x1b\t")
		frame := cli.expect("⏺ answer-" + id)
		rejectFrame(t, frame, "second-a")
		rejectFrame(t, frame, "first-b")
	}
	cli.send(strings.Repeat("\x1b\t", 5))
	frame := cli.expect("[甲 · 已完成]", "⏺ answer-a", "⏺ second-a")
	rejectFrame(t, frame, "answer-e")
	cli.stop(false)
	s.wire.count("", 6)
	s.wire.count("withdraw-f", 0)
	s.index("甲", 2, "")
	for _, id := range []string{"乙", "丙", "丁", "戊"} {
		s.index(id, 1, "")
	}
	for _, id := range []string{"己", "庚", "辛", "壬"} {
		s.index(id, 0, "")
	}
}

func TestParallelEdits(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	s.file("shared", "initial")
	args := []string{"-model", "loopback-search", "-coding", "-workspace", s.workspace, "-state-dir", s.state,
		"-parallel", "4", "-permission-mode", "accept_edits"}
	ids := []string{"one", "two", "three", "four"}
	for _, id := range ids {
		args = append(args, "-session", id)
	}
	cli := s.startArgs("", args)
	cli.expect("[one]    two    three    four\r\n")
	var hash string
	calls := make(map[string]*wireCall)
	for i, id := range ids {
		if i > 0 {
			cli.send("\x1b\t")
		}
		cli.send(id + "\r")
		call, read := codingStep(t, s, cli, s.wire.next(id), "read", map[string]any{"path": "shared"}, nil)
		if read.IsError || !strings.Contains(read.Content, "initial") {
			t.Fatalf("read: %+v", read)
		}
		version := strings.TrimPrefix(strings.Fields(read.Content)[0], "sha256=")
		if i > 0 && version != hash {
			t.Fatal("sessions did not read the same revision")
		}
		hash = version
		calls[id] = call
	}
	for id, call := range calls {
		requestCodingTool(t, call, "edit", map[string]any{"path": "shared", "sha256": hash, "old": "initial", "new": id})
	}
	var winner string
	for range ids {
		select {
		case call := <-s.wire.calls:
			id := call.request.lastUser()
			results := call.request.results()
			if calls[id] == nil || len(results) != 2 {
				t.Fatalf("unexpected reply to %s: %+v", id, results)
			}
			delete(calls, id)
			if results[1].IsError {
				if !strings.Contains(results[1].Content, "文件版本已变化") {
					t.Errorf("%s: %s", id, results[1].Content)
				}
			} else if winner != "" {
				t.Fatalf("two edits succeeded: %s and %s", winner, id)
			} else {
				winner = id
			}
			call.answer("finished-" + id)
		case <-time.After(8 * time.Second):
			t.Fatal("missing concurrent edit result")
		}
	}
	cli.expect("one · 已完成", "two · 已完成", "three · 已完成", "four · 已完成")
	cli.stop(false)
	data, err := os.ReadFile(filepath.Join(s.workspace, "shared"))
	must(t, err)
	if winner == "" || string(data) != winner {
		t.Fatalf("winner %q, stored %q", winner, data)
	}
}

// 从常用的空白入口创建五个会话，验证运行数不被固定在四个，切换后草稿与历史仍隔离。
func TestParallelNewSessions(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	cli := s.startArgs("", []string{"-model", "loopback-search", "-parallel", "5", "-state-dir", s.state})
	cli.expect("SuperAgent", "? 快捷键")
	names := []string{"violet", "indigo", "blue", "green", "yellow"}
	var active []*wireCall
	for i, name := range names {
		if i > 0 {
			cli.send("/new\r")
			cli.expect("SuperAgent", "? 快捷键")
		}
		cli.send(name + "\r")
		call := s.wire.next(name)
		checkHistory(t, call.request, name)
		active = append(active, call)
		cli.expect(name + " · 运行中")
	}
	cli.send("yellow-draft")
	selectConversation(cli, "blue", "blue")
	frame := cli.expect("blue · 运行中")
	rejectFrame(t, frame, "yellow-draft")
	for i, call := range active {
		call.answer("done-" + names[i])
	}
	cli.expect("blue · 已完成", "⏺ done-blue")
	selectConversation(cli, "yellow", "yellow")
	frame = cli.expect("yellow · 已完成", "⏺ done-yellow", "❯ yellow-draft")
	rejectFrame(t, frame, "done-blue")
	cli.send("\x15")
	cli.stop(false)
	s.wire.count("", len(names))
	assertSavedSessions(t, s.state, len(names))
}

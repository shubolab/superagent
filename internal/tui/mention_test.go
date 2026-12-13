package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/environment"
)

func mentionApp(t *testing.T, names ...string) *app {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("file-body-not-in-draft"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return &app{
		ctx: t.Context(), inbox: make(chan notification, 8),
		cfg:   Config{MentionRoot: root, Workspace: dir, Approvals: make(chan Approval), Request: sdk.StartRequest{Tools: []sdk.ToolRef{"command"}}},
		views: []*view{{ready: true}},
	}
}

func receiveMention(t *testing.T, a *app) notification {
	t.Helper()
	select {
	case n := <-a.inbox:
		if _, ok := n.value.(mentionReply); !ok {
			t.Fatalf("unexpected reply: %#v", n)
		}
		return n
	case <-time.After(2 * time.Second):
		t.Fatal("no mention reply")
		return notification{}
	}
}

func TestMentionNavigationAndSelection(t *testing.T) {
	a := mentionApp(t, "a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "src/doc.md")
	v := a.views[0]
	a.key(keyEvent{kind: insert, text: "检查 @"})
	a.key(keyEvent{kind: submit})
	if v.op != nil || v.creating || v.draft.text() != "检查 @" {
		t.Fatal("Enter sent the draft before the menu appeared")
	}
	a.apply(receiveMention(t, a))
	if items := v.mentions(); !slices.Equal(items, []string{"@a.go", "@b.go", "@c.go", "@d.go", "@e.go"}) {
		t.Fatalf("menu: %q", items)
	}
	if frame := a.frame(20, 80); !strings.Contains(frame, "❯ @a.go") || strings.Contains(frame, "file-body-not-in-draft") {
		t.Fatalf("bad menu: %q", frame)
	}
	a.key(keyEvent{kind: moveUp})
	if v.mention.index != 4 {
		t.Fatal("selection did not wrap")
	}
	a.key(keyEvent{kind: moveDown})
	a.key(keyEvent{kind: moveDown})
	a.key(keyEvent{kind: submit})
	if v.op != nil || v.creating || v.draft.text() != "检查 @b.go " || v.mention != nil {
		t.Fatalf("completion sent or replaced the wrong text: %q", v.draft.text())
	}
}

func TestMentionNestedPathsAndEscape(t *testing.T) {
	a := mentionApp(t, "src dir/文件.txt")
	v := a.views[0]
	a.key(keyEvent{kind: insert, text: "看 @s"})
	a.apply(receiveMention(t, a))
	a.key(keyEvent{kind: cancelRun})
	if v.mention != nil || v.draft.text() != "看 @s" {
		t.Fatal("Escape changed input or left the menu open")
	}
	a.key(keyEvent{kind: completeCommand})
	a.apply(receiveMention(t, a))
	a.key(keyEvent{kind: completeCommand})
	if v.draft.text() != "看 @\"src dir/" {
		t.Fatalf("directory completion: %q", v.draft.text())
	}
	a.apply(receiveMention(t, a))
	a.key(keyEvent{kind: submit})
	if v.draft.text() != "看 @\"src dir/文件.txt\" " || v.mention != nil || v.creating {
		t.Fatalf("nested completion: %q", v.draft.text())
	}
}

func TestMentionIgnoresStaleResultsAndPreservesSuffix(t *testing.T) {
	a := mentionApp(t, "README.md", "test.go")
	v := a.views[0]
	v.draft.replace("看 @ 再说明")
	v.draft.cursor = len([]rune("看 @"))
	a.refreshMention(v)
	first := receiveMention(t, a)
	a.key(keyEvent{kind: insert, text: "t"})
	second := receiveMention(t, a)
	a.apply(second)
	a.apply(first)
	if !slices.Equal(v.mentions(), []string{"@test.go"}) {
		t.Fatalf("stale results: %v", v.mentions())
	}
	a.key(keyEvent{kind: completeCommand})
	if v.draft.text() != "看 @test.go 再说明" || v.draft.cursor != len([]rune("看 @test.go")) {
		t.Fatalf("lost suffix or cursor: %+v", v.draft)
	}
}

func TestMentionReplyKeepsItsSessionAndInputLimit(t *testing.T) {
	a := mentionApp(t, "README.md")
	a.views = append(a.views, &view{ready: true})
	a.selected = 1
	text := strings.Repeat("x", maxDraftRunes-2) + " @"
	a.key(keyEvent{kind: insert, text: text})
	a.key(keyEvent{kind: completeCommand})
	a.selected = 0
	a.apply(receiveMention(t, a))
	v := a.views[1]
	if a.views[0].mention != nil || !slices.Equal(v.mentions(), []string{"@README.md"}) {
		t.Fatal("reply was routed to the foreground session")
	}
	a.selected = 1
	a.key(keyEvent{kind: submit})
	if v.creating || v.draft.text() != text || !strings.Contains(v.notice, "输入长度上限") {
		t.Fatalf("oversized completion changed the draft: %d runes, %q", len(v.draft.draft), v.notice)
	}
}

func TestMentionOnlyWhenExplicitlyEditingCodingDraft(t *testing.T) {
	a := mentionApp(t, "a.go")
	v := a.views[0]
	for _, key := range []keyEvent{
		{kind: insert, text: "a@b"},
		{kind: insert, text: "@a", pasted: true},
		{kind: insert, text: "@a "},
	} {
		v.draft = composer{}
		a.key(key)
		if v.mention != nil {
			t.Fatalf("unexpected menu for %#v", key)
		}
	}
	a.cfg.Approvals = nil
	v.draft = composer{}
	a.key(keyEvent{kind: insert, text: "@"})
	if v.mention != nil {
		t.Fatal("read-only sessions must not list the workspace")
	}
}

func TestMentionStaysInsideVisibleWorkspace(t *testing.T) {
	a := mentionApp(t, "ok.go", ".hidden", "src/nested.go", ".git/config", "unsafe\nname")
	root := a.cfg.MentionRoot
	for name, target := range map[string]string{
		"external": t.TempDir(), "alias": "src", "src/back": "..", "link": "ok.go",
	} {
		if err := os.Symlink(target, filepath.Join(a.cfg.Workspace, name)); err != nil {
			t.Fatal(err)
		}
	}
	for prefix, want := range map[string][]string{
		"": {"ok.go", "src/"}, "src/": {"src/nested.go"}, "src/ne": {"src/nested.go"},
		"/": nil, "../": nil, "src/../": nil, ".git/": nil, "external/": nil, "alias/": nil, "src/back/": nil, "src//": nil,
	} {
		if got := environment.MentionPaths(t.Context(), root, prefix); !slices.Equal(got, want) {
			t.Fatalf("prefix %q: got %q want %q", prefix, got, want)
		}
	}
}

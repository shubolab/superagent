package tui

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shubolab/superagent/internal/environment"
)

type mentionMenu struct {
	token  string
	items  []string
	index  int
	timer  *time.Timer
	cancel context.CancelFunc
}

type mentionReply struct {
	menu  *mentionMenu
	paths []string
}

// 只在光标前的独立词上补全，保留邮件地址和光标后的文字。
func (v *view) mentionToken() string {
	c := v.draft
	if !v.editable() || v.search != nil || v.details || c.cursor < len(c.draft) && !unicode.IsSpace(c.draft[c.cursor]) {
		return ""
	}
	for i := c.cursor - 1; i >= 0 && c.draft[i] != '\n'; i-- {
		if c.draft[i] != '@' || i > 0 && !unicode.IsSpace(c.draft[i-1]) {
			continue
		}
		token := string(c.draft[i:c.cursor])
		if path, quoted := strings.CutPrefix(token, "@\""); quoted {
			if strings.ContainsRune(path, '"') {
				return ""
			}
		} else if strings.ContainsFunc(token, unicode.IsSpace) {
			return ""
		}
		return token
	}
	return ""
}

func (v *view) mentions() []string {
	if v.mention == nil || v.mention.token != v.mentionToken() {
		return nil
	}
	return v.mention.items
}

func (a *app) refreshMention(v *view) {
	if a.cfg.MentionRoot == nil || !a.coding() || v != a.views[a.selected] {
		return
	}
	token := ""
	if !v.commandsHidden {
		token = v.mentionToken()
	}
	if m := v.mention; m != nil {
		if m.token == token {
			return
		}
		if m.timer != nil {
			m.timer.Stop()
			m.cancel()
		}
		v.mention = nil
	}
	if token == "" {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	m := &mentionMenu{token: token, cancel: cancel}
	v.mention = m
	query := strings.TrimPrefix(token[1:], "\"")
	dest, root := target{index: a.selected}, a.cfg.MentionRoot
	m.timer = time.AfterFunc(75*time.Millisecond, func() {
		defer cancel()
		paths := environment.MentionPaths(ctx, root, query)
		if ctx.Err() == nil {
			a.post(dest, mentionReply{m, paths})
		}
	})
}

func (v *view) applyMention(reply mentionReply) {
	m := v.mention
	if m == nil || m != reply.menu {
		return
	}
	if m.token != v.mentionToken() {
		v.mention = nil
		return
	}
	m.timer = nil
	for _, name := range reply.paths {
		if strings.ContainsFunc(name, unicode.IsSpace) {
			if strings.HasSuffix(name, "/") {
				name = "\"" + name
			} else {
				name = "\"" + name + "\""
			}
		}
		m.items = append(m.items, "@"+name)
	}
}

func (a *app) mentionKey(v *view, key keyEvent) bool {
	if a.cfg.MentionRoot == nil || !a.coding() {
		return false
	}
	if key.kind == completeCommand || key.kind == submit {
		if key.kind == completeCommand && v.mentionToken() != "" {
			v.commandsHidden = false
		}
		a.refreshMention(v)
	}
	m := v.mention
	if m == nil || m.token != v.mentionToken() {
		return false
	}
	if m.timer == nil && len(m.items) == 0 {
		return false
	}
	if key.kind == cancelRun {
		v.commandsHidden = true
		return true
	}
	if m.timer != nil {
		// 异步查询未结束时，回车只能催促显示候选，不能发送草稿。
		if key.kind == completeCommand || key.kind == submit {
			if m.timer.Stop() {
				m.timer.Reset(0)
			}
			return true
		}
		return key.kind == moveUp || key.kind == moveDown
	}
	switch key.kind {
	case moveUp:
		m.index = (m.index + len(m.items) - 1) % len(m.items)
	case moveDown:
		m.index = (m.index + 1) % len(m.items)
	case completeCommand, submit:
		c := &v.draft
		name := m.items[m.index]
		if c.cursor == len(c.draft) && !strings.HasSuffix(name, "/") {
			name += " "
		}
		start := c.cursor - utf8.RuneCountInString(m.token)
		if len(c.draft)-c.cursor+start+utf8.RuneCountInString(name) > maxDraftRunes {
			v.notice = "补全后超过输入长度上限"
			return true
		}
		c.draft = slices.Delete(c.draft, start, c.cursor)
		c.cursor = start
		v.editDraft(keyEvent{kind: insert, text: name})
	default:
		return false
	}
	return true
}

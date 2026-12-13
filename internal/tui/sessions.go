package tui

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"time"

	sdk "github.com/shubolab/superagent"
	files "github.com/shubolab/superagent/internal/session"
)

type sessionPicker struct {
	query    composer
	selected int
	first    int
	loading  bool
	err      error
	saved    []files.Summary
	cancel   context.CancelFunc
}

type sessionListReply struct {
	picker *sessionPicker
	saved  []files.Summary
	err    error
}

type sessionChoice struct {
	id      sdk.SessionID
	title   string
	updated time.Time
}

func (a *app) viewIndex(id sdk.SessionID) int {
	return slices.IndexFunc(a.views, func(v *view) bool { return v.id == id })
}

func (a *app) newSession() {
	if len(a.views) > 0 {
		v := a.views[a.selected]
		if v.ready && v.session == nil && strings.TrimSpace(v.draft.text()) == "" {
			v.draft = composer{}
			v.permission = a.initialPermission()
			v.allowedCommands = nil
			return
		}
	}
	a.selected = len(a.views)
	a.views = append(a.views, &view{
		id: sdk.SessionID("chat-" + strings.ToLower(rand.Text())), ready: true,
		updated: time.Now(), permission: a.initialPermission(),
	})
}

func conversationTitle(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.Clone(prefix(strings.Join(strings.Fields(plain(line)), " "), 256))
}

func (a *app) openPicker() {
	p := &sessionPicker{}
	a.picker = p
	if a.cfg.ListSessions == nil {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	p.loading, p.cancel = true, cancel
	go func() {
		defer cancel()
		saved, err := a.cfg.ListSessions(ctx)
		a.post(target{}, sessionListReply{p, saved, err})
	}()
}

func (a *app) closePicker() {
	if a.picker.cancel != nil {
		a.picker.cancel()
	}
	a.picker = nil
}

func (a *app) pickerKey(key keyEvent) {
	p := a.picker
	switch key.kind {
	case cancelRun, listSessions, switchSession:
		a.closePicker()
	case newSession:
		a.closePicker()
		a.newSession()
	case moveUp:
		p.selected = max(0, p.selected-1)
	case moveDown:
		p.selected = min(p.selected+1, max(0, len(a.sessionChoices())-1))
	case submit:
		if choices := a.sessionChoices(); p.selected < len(choices) {
			choice := choices[p.selected]
			a.closePicker()
			a.selectSession(choice)
		}
	default:
		if key.kind == insert {
			key.text = strings.ReplaceAll(key.text, "\n", " ")
		}
		before := p.query.text()
		p.query.edit(key)
		if before != p.query.text() {
			p.selected, p.first = 0, 0
		}
	}
}

func (a *app) sessionChoices() []sessionChoice {
	p := a.picker
	if p.loading {
		return nil
	}
	choices := make(map[sdk.SessionID]sessionChoice, len(p.saved))
	for _, item := range p.saved {
		id := sdk.SessionID(item.Session)
		title := conversationTitle(item.Prompt)
		if title == "" {
			title = plain(item.Session)
		}
		choices[id] = sessionChoice{id, title, item.Updated}
	}
	for _, v := range a.views {
		choice, saved := choices[v.id]
		if v.title != "" {
			choice.title = v.title
		} else if v.sendOnLoad != "" {
			choice.title = conversationTitle(v.sendOnLoad)
		} else if !saved && strings.TrimSpace(v.draft.text()) != "" {
			choice.title = "草稿 · " + conversationTitle(v.draft.text())
		}
		if choice.title == "" {
			continue
		}
		choice.id = v.id
		if v.updated.After(choice.updated) {
			choice.updated = v.updated
		}
		choices[v.id] = choice
	}
	query := strings.ToLower(strings.TrimSpace(p.query.text()))
	result := make([]sessionChoice, 0, len(choices))
	for _, item := range choices {
		if strings.Contains(strings.ToLower(item.title), query) || strings.Contains(strings.ToLower(string(item.id)), query) {
			result = append(result, item)
		}
	}
	slices.SortFunc(result, func(left, right sessionChoice) int {
		if order := right.updated.Compare(left.updated); order != 0 {
			return order
		}
		return strings.Compare(string(left.id), string(right.id))
	})
	return result
}

func (a *app) selectSession(choice sessionChoice) {
	if index := a.viewIndex(choice.id); index >= 0 {
		a.selected = index
		return
	}
	a.selected = len(a.views)
	a.views = append(a.views, &view{
		id: choice.id, title: choice.title, updated: choice.updated,
		status: "读取中", permission: a.initialPermission(),
	})
	go a.loadSession(a.selected, choice.id)
}

package tui

import (
	"bufio"
	"context"
	"io"
	"strings"
	"time"
	"unicode"
)

type keyKind uint8

const (
	insert keyKind = iota
	submit
	cancelRun
	switchSession
	newSession
	listSessions
	quit
	backspace
	deleteForward
	moveLeft
	moveRight
	moveUp
	moveDown
	moveHome
	moveEnd
	clearLine
	pageUp
	pageDown
	followLatest
	toggleTools
	showOutput
	steer
	showHelp
	showConfig
	reconnect
	interrupt
	completeCommand
	cycleMode
	toggleBypass
	toggleStash
	reverseSearch
	prefixKey
	editExternal
	killEnd
	killWord
	yank
	wordLeft
	wordRight
)

type keyEvent struct {
	kind   keyKind
	text   string
	pasted bool
	resume chan struct{}
}

type slashCommand struct {
	name, label string
	key         keyKind
}

// 仅匹配完整的命令前缀。含参数、空格或换行的输入保留为消息。
func (v *view) commands() []slashCommand {
	if v.commandsHidden || v.search != nil || !v.editable() || len(v.draft.draft) == 0 || v.draft.draft[0] != '/' {
		return nil
	}
	prefix := v.draft.text()
	var matches []slashCommand
	for _, cmd := range []slashCommand{
		{"/clear", "清空上下文并开始新对话", newSession},
		{"/resume", "恢复历史对话", listSessions},
		{"/help", "快捷键帮助", showHelp},
		{"/bypass", "切换当前会话的免审批模式", toggleBypass},
		{"/output", "完整输出", showOutput},
		{"/new", "新对话", newSession},
		{"/config", "查看当前配置", showConfig},
		{"/sessions", "历史对话", listSessions},
		{"/tools", "展开或收起工具详情", toggleTools},
		{"/switch", "切换会话", switchSession},
	} {
		if strings.HasPrefix(cmd.name, prefix) && (cmd.key != showOutput || len(v.outputs()) > 0) {
			matches = append(matches, cmd)
		}
	}
	return matches
}

type inputRune struct {
	r      rune
	resume chan struct{}
}

func readKeys(ctx context.Context, in io.Reader) <-chan keyEvent {
	input := make(chan inputRune, 128)
	keys := make(chan keyEvent)
	go func() {
		defer close(input)
		reader := bufio.NewReader(in)
		for {
			r, _, err := reader.ReadRune()
			if err != nil {
				return
			}
			// 读到 Ctrl+G 后立即让出终端，不发起下一次 ReadRune 和编辑器抢输入。
			item := inputRune{r: r}
			if r == '\x07' {
				item.resume = make(chan struct{})
			}
			select {
			case input <- item:
			case <-ctx.Done():
				return
			}
			if item.resume != nil {
				select {
				case <-item.resume:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	go func() {
		defer close(keys)
		decodeKeys(ctx, input, keys)
	}()
	return keys
}

const pasteEnd = "\x1b[201~"

func decodeKeys(ctx context.Context, input <-chan inputRune, keys chan<- keyEvent) {
	const escapeDelay = 40 * time.Millisecond
	const (
		normal = iota
		escape
		sequence
		pasting
	)
	emit := func(k keyEvent) bool {
		select {
		case keys <- k:
			return true
		case <-ctx.Done():
			return false
		}
	}
	mode := normal
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var timeout <-chan time.Time
	var sequenceText string
	var paste []rune
	var pasteMarker string
	appendPaste := func(text string) {
		for _, r := range text {
			if len(paste) == maxDraftRunes {
				break
			}
			paste = append(paste, r)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-timeout:
			if mode == escape && !emit(keyEvent{kind: cancelRun}) {
				return
			}
			mode, timeout = normal, nil
		case item, ok := <-input:
			if !ok {
				if mode == escape {
					emit(keyEvent{kind: cancelRun})
				}
				return
			}
			r := item.r
			if item.resume != nil && (mode == pasting || mode == sequence) {
				close(item.resume)
			}
			switch mode {
			case pasting:
				if pasteMarker == "" && r != '\x1b' {
					if len(paste) < maxDraftRunes {
						paste = append(paste, r)
					}
					continue
				}
				pasteMarker += string(r)
				if pasteMarker == pasteEnd {
					text := strings.ReplaceAll(string(paste), "\r\n", "\n")
					paste, pasteMarker, mode = nil, "", normal
					if !emit(keyEvent{kind: insert, text: strings.ReplaceAll(text, "\r", "\n"), pasted: true}) {
						return
					}
				} else if !strings.HasPrefix(pasteEnd, pasteMarker) {
					if r == '\x1b' {
						appendPaste(pasteMarker[:len(pasteMarker)-1])
						pasteMarker = "\x1b"
					} else {
						appendPaste(pasteMarker)
						pasteMarker = ""
					}
				}
				continue
			case sequence:
				if len(sequenceText) < 24 {
					sequenceText += string(r)
				}
				if r >= 0x40 && r <= 0x7e {
					timer.Stop()
					mode, timeout = normal, nil
					if sequenceText == "[200~" {
						mode = pasting
					} else if key, ok := escapeKey(sequenceText); ok && !emit(key) {
						return
					}
				}
				continue
			case escape:
				timer.Stop()
				mode, timeout = normal, nil
				if r == '[' || r == 'O' {
					mode, sequenceText = sequence, string(r)
					timer.Reset(escapeDelay)
					timeout = timer.C
					continue
				}
				if key, ok := escapeKey(string(r)); ok {
					if !emit(key) {
						return
					}
					continue
				}
				if !emit(keyEvent{kind: cancelRun}) {
					return
				}
			}
			if r == '\x1b' {
				mode = escape
				timer.Reset(escapeDelay)
				timeout = timer.C
			} else if key, ok := runeKey(r); ok {
				key.resume = item.resume
				if !emit(key) {
					return
				}
			}
		}
	}
}

func runeKey(r rune) (keyEvent, bool) {
	switch r {
	case '\r':
		return keyEvent{kind: submit}, true
	case '\n':
		return keyEvent{kind: insert, text: "\n"}, true
	case '\t':
		return keyEvent{kind: completeCommand}, true
	case '\x0e':
		return keyEvent{kind: moveDown}, true
	case '\x10':
		return keyEvent{kind: moveUp}, true
	case '\x13':
		return keyEvent{kind: toggleStash}, true
	case '\x03':
		return keyEvent{kind: interrupt}, true
	case '\x04':
		return keyEvent{kind: quit}, true
	case '\b', '\x7f':
		return keyEvent{kind: backspace}, true
	case '\x01':
		return keyEvent{kind: moveHome}, true
	case '\x05':
		return keyEvent{kind: moveEnd}, true
	case '\x12':
		return keyEvent{kind: reverseSearch}, true
	case '\x0c':
		return keyEvent{kind: reconnect}, true
	case '\x0f':
		return keyEvent{kind: toggleTools}, true
	case '\x07':
		return keyEvent{kind: editExternal}, true
	case '\x18':
		return keyEvent{kind: prefixKey}, true
	case '\x1f':
		return keyEvent{kind: showHelp}, true
	case '\x15':
		return keyEvent{kind: clearLine}, true
	case '\x0b':
		return keyEvent{kind: killEnd}, true
	case '\x17':
		return keyEvent{kind: killWord}, true
	case '\x19':
		return keyEvent{kind: yank}, true
	default:
		return keyEvent{kind: insert, text: string(r)}, unicode.IsPrint(r) || isJoiner(r)
	}
}

func escapeKey(seq string) (keyEvent, bool) {
	switch seq {
	case "OP", "[11~":
		return keyEvent{kind: showHelp}, true
	case "[D", "OD":
		return keyEvent{kind: moveLeft}, true
	case "[C", "OC":
		return keyEvent{kind: moveRight}, true
	case "[A", "OA":
		return keyEvent{kind: moveUp}, true
	case "[B", "OB":
		return keyEvent{kind: moveDown}, true
	case "[H", "OH", "[1~", "[7~":
		return keyEvent{kind: moveHome}, true
	case "[F", "OF", "[4~", "[8~":
		return keyEvent{kind: moveEnd}, true
	case "[1;5F", "[4;5~":
		return keyEvent{kind: followLatest}, true
	case "[3~":
		return keyEvent{kind: deleteForward}, true
	case "[5~":
		return keyEvent{kind: pageUp}, true
	case "[6~":
		return keyEvent{kind: pageDown}, true
	case "b", "B", "[1;3D", "[1;5D":
		return keyEvent{kind: wordLeft}, true
	case "f", "F", "[1;3C", "[1;5C":
		return keyEvent{kind: wordRight}, true
	case "[Z", "[9;2u", "[27;2;9~":
		return keyEvent{kind: cycleMode}, true
	case "\t", "[9;3u", "[27;3;9~":
		return keyEvent{kind: switchSession}, true
	case "[13;5u", "[27;5;13~":
		return keyEvent{kind: steer}, true
	case "[13;2u", "[27;2;13~":
		return keyEvent{kind: insert, text: "\n"}, true
	default:
		return keyEvent{}, false
	}
}

func (v *view) commandKey(key *keyEvent) bool {
	commands := v.commands()
	if len(commands) == 0 {
		return false
	}
	v.commandIndex = min(v.commandIndex, len(commands)-1)
	switch key.kind {
	case moveUp:
		v.commandIndex = (v.commandIndex + len(commands) - 1) % len(commands)
	case moveDown:
		v.commandIndex = (v.commandIndex + 1) % len(commands)
	case completeCommand:
		v.draft.replace(commands[v.commandIndex].name)
		v.resetRecall()
	case cancelRun:
		v.commandIndex, v.commandsHidden = 0, true
		v.escapeAt = time.Now()
	case submit:
		key.kind = commands[v.commandIndex].key
		v.draft, v.notice = composer{}, ""
		v.resetRecall()
		return false
	default:
		return false
	}
	return true
}

const doubleKeyDelay = 800 * time.Millisecond

func (a *app) confirmExit(kind keyKind) {
	if a.exitKey == kind && time.Since(a.exitAt) < doubleKeyDelay {
		a.exitRequested = true
		return
	}
	a.exitKey, a.exitAt = kind, time.Now()
}

func (a *app) exitHint() string {
	if time.Since(a.exitAt) >= doubleKeyDelay {
		return ""
	}
	if a.exitKey == interrupt {
		return "再按一次 Ctrl+C 退出"
	}
	return "再按一次 Ctrl+D 退出"
}

func (a *app) expireExitHint() bool {
	if a.exitAt.IsZero() || time.Since(a.exitAt) < doubleKeyDelay {
		return false
	}
	a.exitAt = time.Time{}
	return true
}

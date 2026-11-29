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
)

type keyEvent struct {
	kind keyKind
	text string
}

func readKeys(ctx context.Context, in io.Reader) <-chan keyEvent {
	input := make(chan rune, 128)
	keys := make(chan keyEvent)
	go func() {
		defer close(input)
		reader := bufio.NewReader(in)
		for {
			r, _, err := reader.ReadRune()
			if err != nil {
				return
			}
			select {
			case input <- r:
			case <-ctx.Done():
				return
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

func decodeKeys(ctx context.Context, input <-chan rune, keys chan<- keyEvent) {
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
		case r, ok := <-input:
			if !ok {
				if mode == escape {
					emit(keyEvent{kind: cancelRun})
				}
				return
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
					if !emit(keyEvent{kind: insert, text: strings.ReplaceAll(text, "\r", "\n")}) {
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
				if !emit(keyEvent{kind: cancelRun}) {
					return
				}
			}
			if r == '\x1b' {
				mode = escape
				timer.Reset(escapeDelay)
				timeout = timer.C
			} else if key, ok := runeKey(r); ok && !emit(key) {
				return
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
		return keyEvent{kind: switchSession}, true
	case '\x0e':
		return keyEvent{kind: newSession}, true
	case '\x13':
		return keyEvent{kind: listSessions}, true
	case '\x03', '\x04':
		return keyEvent{kind: quit}, true
	case '\b', '\x7f':
		return keyEvent{kind: backspace}, true
	case '\x01':
		return keyEvent{kind: moveHome}, true
	case '\x05':
		return keyEvent{kind: moveEnd}, true
	case '\x15':
		return keyEvent{kind: clearLine}, true
	default:
		return keyEvent{kind: insert, text: string(r)}, unicode.IsPrint(r) || isJoiner(r)
	}
}

func escapeKey(seq string) (keyEvent, bool) {
	switch seq {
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
	case "[Z":
		return keyEvent{kind: switchSession}, true
	case "[13;2u", "[27;2;13~":
		return keyEvent{kind: insert, text: "\n"}, true
	default:
		return keyEvent{}, false
	}
}

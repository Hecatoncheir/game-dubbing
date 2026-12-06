package models

import (
	"bytes"
	"context"
	"regexp"
	"strings"

	"game-dubbing/internal/activity"
)

var missingSox = regexp.MustCompile(`^(?:/bin/)?(?:ba)?sh: (?:(?:line )?[0-9]+: )?sox: (?:command )?not found$`)

var soxImportWarning = [...]string{
	"SoX could not be found!",
	"If you do not have SoX, proceed here:",
	"- - - http://sox.sourceforge.net/ - - -",
	"If you do (or think that you should) have SoX, double-check your",
	"path variables.",
}

// При импорте Qwen проверяет SoX для кодека 25 Гц. В интерфейсе обучения
// на 12 Гц пропускаем только целое известное сообщение. В журнал оно попадает полностью.
type qwenTrainingOutput struct {
	ctx     context.Context
	partial bytes.Buffer
	pending []string
	matched int
}

func (o *qwenTrainingOutput) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		part, rest, complete := bytes.Cut(p, []byte{'\n'})
		o.partial.Write(part)
		if complete {
			o.line(o.partial.String())
			o.partial.Reset()
		}
		p = rest
	}
	return n, nil
}

func (o *qwenTrainingOutput) line(line string) {
	text := strings.TrimSpace(line)
	if text == "" {
		return
	}
	if text == soxImportWarning[o.matched] {
		o.pending = append(o.pending, line)
		o.matched++
		if o.matched == len(soxImportWarning) {
			for _, message := range o.pending {
				activity.Log(o.ctx, message)
			}
			o.pending, o.matched = nil, 0
		}
		return
	}
	o.showPending()
	if missingSox.MatchString(text) {
		o.pending = append(o.pending, line)
		return
	}
	activity.Action(o.ctx, line)
}

func (o *qwenTrainingOutput) showPending() {
	for _, line := range o.pending {
		activity.Action(o.ctx, line)
	}
	o.pending, o.matched = nil, 0
}

func (o *qwenTrainingOutput) flush() {
	o.line(o.partial.String())
	o.showPending()
}

package dub

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type folderEstimateRequest struct {
	tree    *dubFolders
	dirs    []string
	reuse   bool
	cancel  context.CancelFunc
	checked int
	result  *folderEstimate
	err     error
}

type folderEstimateMsg struct {
	request *folderEstimateRequest
	checked int
	result  *folderEstimate
	err     error
}

// Прокрутка списка не меняет очередь. Новая отметка, смена режима или обновление
// дерева отменяют старый расчёт, даже если его ответ уже отправлен в меню.
func (m *dashboard) syncFolderEstimate() tea.Cmd {
	old := m.estimate
	f := m.folder
	active := m.page == folderPage && m.live == nil && !m.loading && f != nil && f.tree != nil
	if active && old != nil && old.tree == f.tree && old.reuse == !f.forceSynthesis && slices.Equal(old.dirs, f.targets()) {
		return nil
	}
	if old != nil {
		old.cancel()
		m.estimate = nil
	}
	if !active {
		return nil
	}
	ctx, cancel := context.WithCancel(m.selection())
	req := &folderEstimateRequest{tree: f.tree, dirs: slices.Clone(f.targets()), reuse: !f.forceSynthesis, cancel: cancel}
	m.estimate = req
	root, send := f.root, m.send
	return func() tea.Msg {
		defer cancel()
		// Пока пользователь быстро отмечает несколько директорий, диск не трогаем.
		timer := time.NewTimer(200 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		var last time.Time
		result, err := estimateFolders(ctx, root, req.tree, req.dirs, req.reuse, func(checked int) {
			if send != nil && time.Since(last) >= 200*time.Millisecond {
				send(folderEstimateMsg{request: req, checked: checked})
				last = time.Now()
			}
		})
		if ctx.Err() != nil {
			return nil
		}
		return folderEstimateMsg{request: req, result: &result, err: err}
	}
}

func (r *folderEstimateRequest) lines(total, width int) []string {
	if r == nil {
		return nil
	}
	if r.err != nil {
		return []string{paint(warning, "Не удалось оценить очередь · "+clean(r.err.Error()))}
	}
	n := r.result
	if n == nil {
		return []string{fmt.Sprintf("Проверяю готовые WAV… %d/%d", r.checked, total)}
	}
	text := fmt.Sprintf("Прогноз · скопировать %d · оставить на месте %d · озвучить %d", n.copied, n.kept, n.synth)
	if n.resumed != 0 {
		text += fmt.Sprintf(" · уже выполнено %d", n.resumed)
	}
	if n.unavailable != 0 {
		text += fmt.Sprintf(" · проверить файлы %d", n.unavailable)
	}
	return strings.Split(ansi.Wrap(text, width, " "), "\n")
}

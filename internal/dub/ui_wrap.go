package dub

import (
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func wrapRows(rows []string, width int) []string {
	var out []string
	for _, row := range rows {
		out = append(out, strings.Split(ansi.Wrap(row, max(1, width), "/"), "\n")...)
	}
	return out
}

func optionRows(label string, selected bool, width int) []string {
	lines := wrapRows([]string{label}, width-2)
	for i, line := range lines {
		marker := "  "
		if selected && i == 0 {
			marker = "› "
		}
		lines[i] = marker + line
		if selected {
			lines[i] = paint(accent, lines[i])
		}
	}
	return lines
}

// Высота меню измеряется строками на экране, а курсор — пунктами списка.
// Разворачиваем только соседей выбранного пункта, даже для тысяч реплик.
func listPage(header []string, count, selected, width, height int, label func(int) string) []string {
	header = wrapRows(header, width)
	if count == 0 {
		return header
	}
	height = max(1, height)
	selected = max(0, min(selected, count-1))
	rows := optionRows(label(selected), true, width)
	header = header[:min(len(header), max(0, height-len(rows)))]
	budget := height - len(header)
	if len(rows) >= budget {
		return append(header, rows[:budget]...)
	}
	var before [][]string
	space := budget - len(rows)
	for i := selected - 1; i >= 0 && space > 0; i-- {
		prev := optionRows(label(i), false, width)
		if len(prev) > space {
			break
		}
		before = append(before, prev)
		space -= len(prev)
	}
	for _, block := range slices.Backward(before) {
		header = append(header, block...)
	}
	header = append(header, rows...)
	for i := selected + 1; i < count && space > 0; i++ {
		next := optionRows(label(i), false, width)
		n := min(len(next), space)
		header = append(header, next[:n]...)
		space -= n
	}
	return header
}

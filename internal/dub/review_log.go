package dub

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"game-dubbing/internal/activity"
)

// Старые журналы содержат коэффициент длительности Rubber Band для каждой
// обработанной части. Привязываем результат к процессу, пути и времени записи WAV.
var renderLog = regexp.MustCompile(`^time=(\S+) level=INFO msg=("(?:[^"\\]|\\.)*") pid=([0-9]+)(?: |$)`)
var savedWAV = regexp.MustCompile(`^Озвучено «.*». Сохранено [0-9]+ отсчётов в (.+)\.$`)

func (p *profile) loggedSpeeds(ctx context.Context) (map[string]float64, error) {
	path := activity.JournalPath(ctx)
	out := map[string]float64{}
	if path == "" {
		return out, nil
	}
	pending := map[string]string{}
	for _, l := range p.Lines {
		s := p.Progress.Lines[l.ID]
		if s.State == "ready" && !s.Reviewed && s.MaxSpeed == 0 {
			wav, err := filepath.Abs(p.file(p.Paths.Translate, l.ID+".wav"))
			if err != nil {
				return nil, err
			}
			pending[wav] = l.ID
		}
	}
	if len(pending) == 0 {
		return out, nil
	}
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(path), "????-??-??.log"))
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		if err := readRenderLog(ctx, path, pending, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readRenderLog(ctx context.Context, path string, pending map[string]string, out map[string]float64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	type measurement struct {
		start time.Time
		speed float64
	}
	runs := map[string]measurement{}
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 4096), 4<<20)
	for s.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := s.Text()
		if !strings.Contains(line, "msg=\"Оригинал ") && !strings.Contains(line, "msg=\"Using time ratio ") && !strings.Contains(line, "msg=\"Озвучено «") {
			continue
		}
		fields := renderLog.FindStringSubmatch(line)
		if fields == nil {
			continue
		}
		msg, err := strconv.Unquote(fields[2])
		if err != nil {
			continue
		}
		id := fields[3]
		at, err := time.Parse(time.RFC3339Nano, fields[1])
		if err != nil {
			continue
		}
		if strings.HasPrefix(msg, "Оригинал ") {
			runs[id] = measurement{start: at, speed: 1}
			continue
		}
		m, ok := runs[id]
		if !ok {
			continue
		}
		if rest, ok := strings.CutPrefix(msg, "Using time ratio "); ok {
			value, _, ok := strings.Cut(rest, " and frequency ratio ")
			ratio, err := strconv.ParseFloat(value, 64)
			if ok && err == nil && ratio > 0 {
				m.speed = max(m.speed, 1/ratio)
				runs[id] = m
			}
			continue
		}
		delete(runs, id)
		match := savedWAV.FindStringSubmatch(msg)
		if match == nil {
			continue
		}
		wav, err := filepath.Abs(match[1])
		if err != nil {
			return err
		}
		lineID, ok := pending[wav]
		if !ok {
			continue
		}
		stat, err := os.Stat(wav)
		if err != nil {
			continue
		}
		when := stat.ModTime()
		if !when.Before(m.start.Add(-time.Millisecond)) && when.Before(at.Add(time.Millisecond)) {
			out[lineID] = m.speed
		}
	}
	if err := s.Err(); err != nil {
		return fmt.Errorf("чтение журнала %s: %w", path, err)
	}
	return nil
}

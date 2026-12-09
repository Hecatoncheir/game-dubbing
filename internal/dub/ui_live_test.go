package dub

import (
	"context"
	"errors"
	"game-dubbing/internal/models"
	"net/http"
	"strings"
	"testing"
	"time"

	"game-dubbing/internal/activity"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestLiveEstimateUsesOnlyRemainingWorkAcrossGames(t *testing.T) {
	profileA := &profile{spec: spec{Lines: make([]lineSpec, 10), Progress: progress{Adapted: 10, Translated: 10, Dubbed: 9}}}
	profileB := &profile{spec: spec{Lines: make([]lineSpec, 2), Progress: progress{Translated: 2, Adapted: 2}}}
	r := newRunProgress("Операция", "render", []gameEntry{{root: "a", profile: profileA}, {root: "b", profile: profileB}})
	start := time.Unix(500, 0)
	r.update(activity.Event{Game: "a"}, start)
	r.update(activity.Event{Stage: audioStage, Item: "реплика", Done: 9, Total: 10}, start)
	if _, ok := r.remaining(start.Add(time.Second)); ok {
		t.Fatal("готовые ранее дубли попали в замеры")
	}
	r.update(activity.Event{Stage: audioStage, Done: 10, Total: 10}, start.Add(8*time.Second))
	r.update(activity.Event{Game: "b"}, start.Add(10*time.Second))
	r.update(activity.Event{Stage: audioStage, Item: "герой", Total: 2}, start.Add(12*time.Second))
	if left, ok := r.remaining(start.Add(14 * time.Second)); !ok || left != 14*time.Second {
		t.Fatal(left, ok)
	}
	if got := r.totals(audioStage); got != (count{10, 12}) {
		t.Fatal(got)
	}
}

func TestLiveViewKeepsActiveStageAndBounds(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	r := newRunProgress("Сборка примера", "build", nil)
	r.update(activity.Event{Game: "demo"}, r.started)
	for _, stage := range workStages[:5] {
		r.update(activity.Event{Stage: stage, Done: 9, Total: 10}, r.started)
	}
	r.update(activity.Event{Stage: audioStage, Done: 9, Total: 10, Item: "Роберт · cinema/пример"}, r.started)
	for i := 0; i < 20; i++ {
		r.note(strings.Repeat("звук ", i+1))
	}
	r.note("OpenVoice V2 переносит тембр")
	m := &dashboard{live: &liveJob{runProgress: r}}
	for _, size := range [][2]int{{32, 14}, {54, 20}, {94, 25}} {
		m.width, m.height = size[0], size[1]
		view := m.View()
		for _, s := range []string{"Прошло", "Осталось", "Озвучка", "OpenVoice", "9/10"} {
			if !strings.Contains(view, s) {
				t.Fatalf("нет %q в окне %v:\n%s", s, size, view)
			}
		}
		lines := strings.Split(view, "\n")
		if len(lines) > m.height || len(r.history) > 8 {
			t.Fatal(len(lines), len(r.history))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > m.width {
				t.Fatal(line)
			}
		}
	}
}

func TestLiveCancellationWaitsForWorker(t *testing.T) {
	m := &dashboard{ctx: context.Background(), send: func(tea.Msg) {}}
	started := make(chan struct{})
	finish := make(chan struct{})
	client := ollama
	t.Cleanup(func() { ollama = client })
	ollama = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	cmd := m.startLive("Операция", "text", nil, func(ctx context.Context) error {
		err := checkOllamaDevice(ctx, models.CPU)
		<-finish
		return err
	})
	commands := cmd().(tea.BatchMsg)
	result := make(chan tea.Msg, 1)
	go func() { result <- commands[1]() }()
	<-started
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.live == nil || !m.live.stopping || !m.live.ended.IsZero() {
		t.Fatal("интерфейс закрылся до окончания записи")
	}
	close(finish)
	m.Update(<-result)
	if m.live.ended.IsZero() || !m.live.stopping || !errors.Is(m.live.err, context.Canceled) {
		t.Fatal(m.live.err)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.live != nil {
		t.Fatal("экран остался открыт")
	}
}

func TestFirstQuitFinishesUnitSecondQuitInterrupts(t *testing.T) {
	key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("й")}
	for _, second := range []bool{false, true} {
		m := &dashboard{ctx: context.Background(), send: func(tea.Msg) {}, height: 12, width: 60}
		started := make(chan context.Context, 1)
		finish := make(chan struct{})
		cmd := m.startLive("Обучение", "lora", nil, func(ctx context.Context) error {
			started <- ctx
			select {
			case <-finish:
				return nextUnit(ctx)
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		result := make(chan tea.Msg, 1)
		go func() { result <- cmd().(tea.BatchMsg)[1]() }()
		ctx := <-started
		m.Update(key)
		if ctx.Err() != nil || !errors.Is(nextUnit(ctx), context.Canceled) || !strings.Contains(m.View(), "Q ещё раз") {
			t.Fatal("первое нажатие должно дождаться текущей работы", m.View())
		}
		if second {
			m.Update(key)
			if ctx.Err() == nil || !strings.Contains(m.View(), "Остановка текущего процесса") {
				t.Fatal("повторное нажатие должно отменить работу", m.View())
			}
		}
		close(finish)
		_, quit := m.Update(<-result)
		if quit == nil {
			t.Fatal("после завершения программа должна выйти")
		}
		if _, ok := quit().(tea.QuitMsg); !ok {
			t.Fatal("ожидался выход")
		}
	}
}

func TestExitViewShowsCurrentCharacterProgress(t *testing.T) {
	start := time.Unix(100, 0)
	j := liveJob{runProgress: newRunProgress("LoRA", "lora", nil), quitAt: start}
	j.update(activity.Event{Stage: loraStage, Item: "robert"}, start)
	j.update(activity.Event{Message: "Отбор", Done: 10, Total: 100}, start)
	j.update(activity.Event{Message: "Отбор", Done: 20, Total: 100}, start.Add(5*time.Second))
	if view := j.exitView(75, 12, start.Add(5*time.Second)); !strings.Contains(view, "До конца отбора ≈ 00:40") || !strings.Contains(view, "robert") {
		t.Fatal(view)
	}
	j.update(activity.Event{Message: "Проход 1/5 · ошибка 9.5"}, start.Add(time.Minute))
	j.update(activity.Event{Message: "Проход 2/5 · ошибка 6.0"}, start.Add(70*time.Second))
	if view := j.exitView(75, 12, start.Add(71*time.Second)); !strings.Contains(view, "2/5") || !strings.Contains(view, "Осталось ≈ 00:29") {
		t.Fatal(view)
	}
}

func TestLiveLoRACountsSurviveModelMessagesAndReset(t *testing.T) {
	j := liveJob{runProgress: newRunProgress("LoRA", "lora", nil)}
	now := j.started
	j.update(activity.Event{Stage: loraStage, Item: "hero"}, now)
	s := activity.LoRASelection{Found: 240, Candidates: 104, Accepted: 17, Limit: maxCosyClips}
	j.update(activity.Event{LoRA: &s, Done: 27, Total: 104}, now)
	j.update(activity.Event{Message: "Проход 1/3"}, now)
	for _, width := range []int{34, 96} {
		view := strings.Join(j.lines(width, 20, now), "\n")
		for _, label := range []string{"Найдено 240", "104", "Принято 17/120", "Проход 1/3"} {
			if !strings.Contains(view, label) {
				t.Fatalf("нет %q в окне %d:\n%s", label, width, view)
			}
		}
	}
	j.update(activity.Event{Stage: loraStage, Item: "other"}, now)
	if j.selection != nil {
		t.Fatal("чужие счётчики при смене персонажа")
	}
}

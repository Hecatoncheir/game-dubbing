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

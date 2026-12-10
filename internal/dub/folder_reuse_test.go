package dub

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"game-dubbing/internal/activity"
)

func TestFolderQueueReusesNewestCompatibleWAVAndResumes(t *testing.T) {
	fixture, _, _ := reviewFixture(t)
	root := fixture.root
	ids := []string{"episode-06/b", "episode-05/a", "episode-07/c", "episode-08/old", "episode-08/new", "episode-08/corrupt", "episode-08/original", "episode-08/long", "episode-08/other-text", "episode-08/other-actor"}
	var extra, files strings.Builder
	for _, id := range ids {
		actor := "hero"
		if strings.HasSuffix(id, "other-actor") {
			actor = "other"
		}
		fmt.Fprintf(&extra, "  - {id: %s, character: %s}\n", id, actor)
		fmt.Fprintf(&files, "    - {format: wav, target: Audio/%s.wav, line: %s}\n", id, id)
	}
	spec := strings.Replace(exampleSpec, "package:", extra.String()+"package:", 1) + files.String()
	spec = strings.Replace(spec, "characters:\n", "characters:\n  other: {reference: s/one.wav, fingerprint: other.json}\n", 1)
	write := func(path string, data []byte) {
		t.Helper()
		if err := atomicWrite(path, data); err != nil {
			t.Fatal(err)
		}
	}
	write(fixture.file("spec.yaml", ""), []byte(spec))
	fingerprint, err := os.ReadFile(fixture.file(fixture.Paths.Characters, "hero.json"))
	if err != nil {
		t.Fatal(err)
	}
	write(fixture.file(fixture.Paths.Characters, "other.json"), fingerprint)
	p, err := readProfile(root, "render")
	if err != nil {
		t.Fatal(err)
	}
	p.inspectVoices()
	p.Progress.Lines = map[string]lineState{}
	base := time.Unix(1600000000, 0)
	for i, l := range p.Lines {
		if l.ID == "s/one" {
			continue
		}
		text := "Д+ома."
		if strings.HasSuffix(l.ID, "other-text") {
			text = "Дом+а."
		}
		for _, dir := range []string{p.Paths.DubText, p.Paths.TranslateText} {
			write(p.file(dir, l.ID+".txt"), []byte(text+"\n"))
		}
		// Разные исходные исполнения одной длительности.
		original := testPCM(1, int16(100+i), 0)
		wav := testPCM(1, int16(i+1), 0)
		if strings.HasSuffix(l.ID, "/long") {
			original, wav = testPCM(1, 0, 1, 2), testPCM(1, 3, 4, 5)
		}
		write(p.file(p.Paths.Original, l.ID+".wav"), original)
		file := p.file(p.Paths.Translate, l.ID+".wav")
		modified := base.Add(time.Duration(i) * time.Second)
		if err := atomicWriteTime(file, wav, modified); err != nil {
			t.Fatal(err)
		}
		s := p.inspectLine(l, lineState{})
		s.State, s.Audio, s.Words = "ready", textDigest(wav), textDigest([]byte(text+"\n"))
		s.AccentText, s.MaxSpeed = accentSignature(text), 1.05
		if strings.HasSuffix(l.ID, "/original") {
			write(file, original)
			s.UseOriginal, s.Audio = true, textDigest(original)
		}
		if strings.HasSuffix(l.ID, "/corrupt") {
			write(file, testPCM(1, 123, 123))
		}
		p.Progress.Lines[l.ID] = s
	}
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	source := "episode-08/new"
	wantHash := p.Progress.Lines[source].Audio
	sourceStat, err := os.Stat(p.file(p.Paths.Translate, source+".wav"))
	if err != nil {
		t.Fatal(err)
	}
	dirs := []string{"episode-05", "episode-06", "episode-07"}
	ctx := withEngine(context.Background(), sileroTTS)
	tree, err := p.dubFolders(allPrepared)
	if err != nil {
		t.Fatal(err)
	}
	checkEstimate := func(reuse bool, want folderEstimate) {
		t.Helper()
		got, err := estimateFolders(ctx, root, tree, dirs, reuse, nil)
		if err != nil || got != want {
			t.Fatalf("прогноз %+v, ожидался %+v: %v", got, want, err)
		}
		api := dubbingMCP{filepath.Dir(root)}
		args := redubArg{Game: filepath.Base(root), Folders: []string{dirs[2], dirs[0], dirs[1], dirs[0]}, ForceSynthesis: !reuse}
		result, err := api.estimateRedub(ctx, args)
		if err != nil || result["copy"] != got.copied || result["keep"] != got.kept || result["synthesize"] != got.synth ||
			result["resumed"] != got.resumed || result["unavailable"] != got.unavailable || result["total"] != len(dirs) {
			t.Fatalf("прогноз MCP расходится с CLI: %v, %v", result, err)
		}
	}
	checkEstimate(true, folderEstimate{copied: 3})
	checkEstimate(false, folderEstimate{synth: 3})
	stop := make(chan struct{})
	var recorded []string
	observe := func(e activity.Event) {
		if e.Stage == audioStage && e.Item != "" {
			recorded = append(recorded, e.Item)
		}
		if e.Stage == audioStage && e.Done == 1 && e.Item == "" {
			select {
			case <-stop:
			default:
				close(stop)
			}
		}
	}
	first := activity.Observe(activity.WithGracefulStop(ctx, stop), observe)
	if err := renderFolders(first, root, allPrepared, true, dirs...); !activity.Canceled(err) {
		t.Fatalf("ожидалась остановка после первой реплики: %v", err)
	}
	checkEstimate(true, folderEstimate{resumed: 1, copied: 2})
	checkEstimate(false, folderEstimate{synth: 3})
	if err := renderFolders(activity.Observe(ctx, observe), root, allPrepared, true, dirs...); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recorded, []string{"hero · episode-05/a", "hero · episode-06/b", "hero · episode-07/c"}) {
		t.Fatalf("порядок или продолжение очереди: %v", recorded)
	}
	p, err = readProfile(root, "render")
	if err != nil {
		t.Fatal(err)
	}
	p.inspectVoices()
	if len(p.Progress.FolderRuns) != 0 || p.Progress.Archive != "pending" {
		t.Fatal("не завершена очередь", p.Progress.FolderRuns, p.Progress.Archive)
	}
	for _, l := range p.Lines {
		if !slices.Contains(ids[:3], l.ID) {
			continue
		}
		s := p.inspectLine(l, p.Progress.Lines[l.ID])
		st, err := os.Stat(p.file(p.Paths.Translate, l.ID+".wav"))
		if err != nil || st.ModTime() != sourceStat.ModTime() || s.State != "ready" || s.Audio != wantHash || s.UseOriginal {
			t.Fatalf("для %s ожидалась побайтная копия свежего дубля с исходной датой: %v %v", l.ID, s, err)
		}
	}
	target := lineSpec{ID: "episode-05/a", Character: "hero"}
	takes, err := p.indexFolderTakes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	file := p.file(p.Paths.Translate, target.ID+".wav")
	newest := sourceStat.ModTime().Add(time.Hour)
	if err := os.Chtimes(file, newest, newest); err != nil {
		t.Fatal(err)
	}
	checkEstimate(true, folderEstimate{kept: 1, copied: 2})
	_, used, err := p.prepareFolderTake(ctx, target, &recorder{}, takes)
	if err != nil || used != target.ID {
		t.Fatal("у цели уже самый свежий WAV", used, err)
	}
	_, used, err = p.prepareFolderTake(ctx, target, &recorder{}, nil)
	if err != nil || used != "" {
		t.Fatal("при принудительном синтезе нельзя брать готовый дубль", used, err)
	}
	// Две реплики требуют записи, у третьей уже лежит готовый свежий WAV.
	missing := p.file(p.Paths.Translate, ids[0]+".wav")
	broken := p.file(p.Paths.Translate, ids[2]+".wav")
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	write(broken, []byte("неполный WAV"))
	ordinary, err := p.dubFolders(missingWAV)
	if err != nil {
		t.Fatal(err)
	}
	n, err := estimateFolders(ctx, root, ordinary, dirs, true, nil)
	if err != nil || n != (folderEstimate{copied: 2}) {
		t.Fatalf("прогноз обычной озвучки: %+v, %v", n, err)
	}
	if err := renderFolders(ctx, root, missingWAV, true, dirs...); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{missing, broken} {
		if hash, err := fileDigest(path); err != nil || hash != wantHash {
			t.Fatalf("не восстановлен WAV %s: %v", path, err)
		}
	}
	if st, err := os.Stat(file); err != nil || !st.ModTime().Equal(newest) {
		t.Fatal("обычная озвучка заменила готовую запись", err)
	}
	for _, l := range p.Lines {
		if err := os.Remove(p.file(p.Paths.Translate, l.ID+".wav")); err != nil {
			t.Fatal(err)
		}
	}
	// Будущий дубль первой реплики сможет озвучить две следующие даже без WAV на диске.
	checkEstimate(true, folderEstimate{synth: 1, copied: 2})
	if err := os.Remove(p.file(p.Paths.Original, target.ID+".wav")); err != nil {
		t.Fatal(err)
	}
	checkEstimate(true, folderEstimate{unavailable: 1, synth: 1, copied: 1})
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("предпросмотр создал выходной WAV", err)
	}
}

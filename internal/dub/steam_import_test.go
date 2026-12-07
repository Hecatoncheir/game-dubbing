package dub

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func steamFixture(t *testing.T) (dubbingMCP, string) {
	t.Helper()
	root, library := t.TempDir(), t.TempDir()
	t.Setenv("GAME_DUBBING_STEAM_ROOT", root)
	write := func(name, content string) {
		t.Helper()
		if err := atomicWrite(name, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "steamapps/libraryfolders.vdf"), fmt.Sprintf(`"libraryfolders" { "0" { "path" %q } "1" { "path" %q } }`, root, library))
	write(filepath.Join(library, "steamapps/appmanifest_42.acf"), `"AppState" { "appid" "42" "name" "Игра" "installdir" "My Game" "UserConfig" { "name" "чужое имя" } }`)
	game := filepath.Join(library, "steamapps/common/My Game")
	if err := os.MkdirAll(game, 0700); err != nil {
		t.Fatal(err)
	}
	return dubbingMCP{t.TempDir()}, game
}

func TestSteamEpisodeImport(t *testing.T) {
	a, game := steamFixture(t)
	ctx := context.Background()
	id := "Voice/Part1/Ida/line"
	wav := testPCM(1, 1, 2, 3, 4)
	write := func(path string, data []byte) {
		t.Helper()
		if err := atomicWrite(path, data); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string][]byte{id + ".WAV": wav, id + ".en.txt": []byte("Less water!"), id + ".ru.txt": []byte("Меньше воды!"), "Audio/voices.bank": {1}} {
		write(filepath.Join(game, name), data)
	}
	g, err := steamGame(ctx, "42")
	if err != nil || g.Name != "Игра" || g.Dir != game {
		t.Fatal(g, err)
	}
	view, err := inspectSteam(ctx, steamArg{AppID: "42"})
	if err != nil || view["formats"].(map[string]int)["fmod"] != 1 {
		t.Fatal(view, err)
	}
	in := steamImportArg{AppID: "42", Sources: []steamSource{{"Voice/Part1", "ida"}}}
	plan, err := a.prepareSteam(ctx, in)
	root := filepath.Join(a.games, "Steam-42")
	if err != nil || plan["added"] != 1 || plan["paired_subtitles"] != 1 {
		t.Fatal(plan, err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("просмотр записал профиль", err)
	}
	in.Apply = true
	if _, err := a.prepareSteam(ctx, in); err != nil {
		t.Fatal(err)
	}
	p, err := readProfile(root, "build")
	if err != nil {
		t.Fatal(err)
	}
	texts, err := p.texts(id)
	if err != nil || texts.Official != "Меньше воды!" || texts.Source != "Less water!" || texts.Translation != "" || texts.Prepared != "" {
		t.Fatal(texts, err)
	}
	dub := testPCM(1, 5, 6, 7)
	write(p.file(p.Paths.Translate, id+".wav"), dub)
	if err = p.save(); err != nil {
		t.Fatal(err)
	}
	before, err := fileDigest(filepath.Join(root, "spec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.prepareSteam(ctx, in)
	if err != nil || result["added"] != 0 {
		t.Fatal(result, err)
	}
	next := "Voice/Part2/line.wav"
	write(filepath.Join(game, next), wav)
	in.Sources = []steamSource{{next, "ida"}}
	result, err = a.prepareSteam(ctx, in)
	if err != nil || result["added"] != 1 || result["total"] != 2 {
		t.Fatal(result, err)
	}
	after, err := fileDigest(filepath.Join(root, "spec.yaml"))
	if err != nil || before != after {
		t.Fatal("изменилось описание профиля")
	}
	p, err = readProfile(root, "build")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Characters) != 1 || p.Characters["ida"].Reference != id+".wav" {
		t.Fatal(p.Characters)
	}
	got, err := fileDigest(p.file(p.Paths.Translate, id+".wav"))
	if err != nil || got != textDigest(dub) {
		t.Fatal("потерян готовый дубль")
	}
	write(p.file(p.Paths.Translate, next), dub)
	if err := p.pack(ctx, ""); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(p.file(p.Paths.Dist, p.Package.Archive))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if len(z.File) != 2 || z.File[0].Name != id+".WAV" || z.File[1].Name != next {
		t.Fatal(z.File)
	}
	lock, err := openProfileLock(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.prepareSteam(ctx, in)
	lock.Close()
	if err == nil || !strings.Contains(err.Error(), "занят") {
		t.Fatal(err)
	}
	write(filepath.Join(game, next), dub)
	if _, err := a.prepareSteam(ctx, in); err == nil {
		t.Fatal("перезаписан изменившийся оригинал")
	}
}

func TestSteamUnsupportedSources(t *testing.T) {
	a, game := steamFixture(t)
	raw := testPCM(1, 12)
	if err := atomicWrite(filepath.Join(game, "bad.wav"), []byte("Wwise")); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(game, "bank.bnk"), raw); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(game, "outside")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../outside", "outside", "bad.wav", "bank.bnk"} {
		in := steamImportArg{AppID: "42", Sources: []steamSource{{path, "hero"}}, Apply: true}
		if _, err := a.prepareSteam(context.Background(), in); err == nil {
			t.Fatal("принят путь", path)
		}
	}
	if files, err := os.ReadDir(a.games); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

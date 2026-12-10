package dub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/pflag"
)

type dubbingMCP struct{ games string }
type gameArg struct {
	Game string `json:"game" jsonschema:"Имя директории игры внутри Games"`
}
type lineArg struct {
	Engine string `json:"engine,omitempty" jsonschema:"Движок для предварительного просмотра текста синтеза"`
	Game   string `json:"game"`
	ID     string `json:"id" jsonschema:"Полный ID реплики внутри профиля"`
}
type searchArg struct {
	Game      string `json:"game"`
	Query     string `json:"query,omitempty" jsonschema:"Фрагмент ID или текста на исходном или русском языке"`
	Character string `json:"character,omitempty"`
	Folder    string `json:"folder,omitempty" jsonschema:"Относительная вложенная директория идентификаторов с учётом вложенности"`
	Dubbed    bool   `json:"dubbed,omitempty" jsonschema:"Только реплики с готовым дублем по сохранённому прогрессу"`
	DubText   bool   `json:"dub_text_only,omitempty" jsonschema:"Искать только в подготовленном TXT озвучки"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty" jsonschema:"Размер страницы от 1 до 100, по умолчанию 20"`
}
type reviewArg struct {
	Game        string  `json:"game"`
	Folder      string  `json:"folder,omitempty"`
	WhisperOnly bool    `json:"whisper_only,omitempty"`
	MinSpeed    float64 `json:"min_speed,omitempty"`
	Offset      int     `json:"offset,omitempty"`
	Limit       int     `json:"limit,omitempty"`
}
type audioArg struct {
	Game string `json:"game"`
	ID   string `json:"id"`
	Take string `json:"take" jsonschema:"original, current или ID пробного дубля"`
}
type choiceArg struct {
	Game      string `json:"game"`
	ID        string `json:"id"`
	Take      string `json:"take" jsonschema:"current, original или ID прослушанной пробы"`
	Revision  string `json:"revision" jsonschema:"Версия из get_line или завершённого compare_takes"`
	Propagate bool   `json:"propagate,omitempty" jsonschema:"Применить пробу к репликам того же персонажа с прежним текстом"`
}
type jobArg struct {
	Game string `json:"game"`
	Job  string `json:"job" jsonschema:"Номер задания из start_job или compare_takes"`
}
type object = map[string]any

func registerTool[I any](s *mcp.Server, name, desc string, readOnly bool, run func(context.Context, I) (object, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, any, error) {
		data, err := run(ctx, in)
		return nil, data, err
	})
}

func runMCP(ctx context.Context, args []string) error {
	f := pflag.NewFlagSet("mcp", pflag.ContinueOnError)
	f.Usage = func() { fmt.Fprintln(os.Stderr, "Запуск: game-dubbing mcp [--games Games]"); f.PrintDefaults() }
	games := f.String("games", "Games", "Каталог профилей игр")
	if err := f.Parse(args); err != nil {
		return err
	}
	if err := noArgs("mcp", f.Args()); err != nil {
		return err
	}
	root, err := filepath.Abs(*games)
	if err != nil {
		return err
	}
	a := dubbingMCP{root}
	if err = os.MkdirAll(root, 0755); err != nil {
		return err
	}
	return a.server().Run(ctx, &mcp.StdioTransport{})
}
func (a dubbingMCP) server() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "game-dubbing", Version: "1.0.0"}, nil)
	registerTool(s, "list_steam_games", "Установленные игры в локальных библиотеках Steam.", true, steamGames)
	registerTool(s, "inspect_steam_game", "Типы файлов и примеры путей в игре или выбранной директории.", true, inspectSteam)
	registerTool(s, "prepare_steam_episode", "Проверить или импортировать отдельные WAV персонажей в профиль. По умолчанию только просмотр.", false, a.prepareSteam)
	registerTool(s, "list_games", "Профили игр и последний сохранённый прогресс.", true, a.listGames)
	registerTool(s, "search_lines", "Поиск по ID, персонажу, исходному, официальному и подготовленному тексту.", true, a.search)
	registerTool(s, "get_line", "Тексты, длительность, таймкоды дорожки, исходный WAV, дубль и версия для выбора.", true, a.line)
	registerTool(s, "list_review", "Реплики из «Требуют прослушивания» по убыванию ускорения, с причинами.", true, a.review)
	registerTool(s, "compare_takes", "Записать в фоне пробные дубли одной реплики. Возвращает job для get_job. Готовые WAV и TXT сохраняются до select_take.", false, a.compare)
	registerTool(s, "select_take", "Принять прослушанную пробу, оставить current или скопировать original.", false, a.selectTake)
	registerTool(s, "save_dub_text", "Сохранить текст дубля и обновить реплики того же персонажа с прежним текстом.", false, a.saveDubText)
	registerTool(s, "list_dub_folders", "Показать вложенные директории подготовленных текстов и количество реплик для выбора перед переозвучкой.", true, a.listDubFolders)
	registerTool(s, "estimate_redub_folders", "Прогноз переозвучки выбранных директорий без запуска. Возвращает число WAV для копирования (copy), сохранения на месте (keep) и нового синтеза (synthesize).", true, a.estimateRedub)
	registerTool(s, "start_job", "Запустить фоновый этап или обработку директорий. Для render_folders и redub_folder можно заранее вызвать estimate_redub_folders с теми же директориями и режимом.", false, a.start)
	registerTool(s, "get_job", "Состояние задания, прогресс, последние действия, память и готовые пробы.", true, a.status)
	registerTool(s, "list_jobs", "Задания выбранной игры, начиная с последних.", true, a.jobs)
	registerTool(s, "stop_job", "Запросить штатную остановку после текущей единицы работы.", false, a.stop)
	registerTool(s, "list_preparations", "Поддерживаемые установленные игры и инструкции подготовки.", true, listPreparations)
	registerTool(s, "prepare_game", "Подготовить профиль установленной игры по инструкции.", false, a.prepareGame)
	registerTool(s, "get_profile_status", "Готовность этапов, архива и список персонажей профиля.", true, a.profileStatus)
	registerTool(s, "list_engines", "Движки, доступность моделей и число LoRA.", true, a.engines)
	registerTool(s, "get_environment", "Проверка окружения и план установки для выбранного движка.", true, getEnvironment)
	registerTool(s, "install_environment", "Выполнить план подготовки окружения после подтверждения.", false, installEnvironment)
	registerTool(s, "remove_engine", "Удалить файлы выбранного движка, его LoRA или оба набора после подтверждения.", false, a.deleteEngine)
	mcp.AddTool(s, &mcp.Tool{Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, Name: "get_audio", Description: "Получить WAV оригинала, готовой озвучки или пробы для прослушивания."}, a.audio)
	return s
}
func (a dubbingMCP) root(game string) (string, error) {
	if !localPath(game) || filepath.Base(game) != game {
		return "", errors.New("укажите имя директории из list_games")
	}
	dir := filepath.Join(a.games, game)
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("профиль должен быть каталогом в Games")
	}
	return dir, nil
}
func (a dubbingMCP) profile(game string) (*profile, error) {
	root, err := a.root(game)
	if err != nil {
		return nil, err
	}
	return readProfile(root, "status")
}
func (a dubbingMCP) listGames(ctx context.Context, _ struct{}) (object, error) {
	dirs, err := os.ReadDir(a.games)
	if err != nil {
		return nil, err
	}
	rows := []object{}
	for _, d := range dirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !profileDirectory(d) {
			continue
		}
		if _, err := os.Stat(filepath.Join(a.games, d.Name(), "spec.yaml")); os.IsNotExist(err) {
			continue
		}
		p, err := a.profile(d.Name())
		r := object{"game": d.Name()}
		if err != nil {
			r["error"] = err.Error()
		} else {
			r["title"] = p.Game
			r["total"] = len(p.Lines)
			r["dubbed"] = p.Progress.Dubbed
			r["translated"] = p.Progress.Translated
		}
		rows = append(rows, r)
	}
	return object{"games": rows}, nil
}
func pagination(offset, limit int) (int, error) {
	if offset < 0 || limit < 0 || limit > 100 {
		return 0, errors.New("offset должен быть неотрицательным, limit — от 1 до 100")
	}
	if limit == 0 {
		return 20, nil
	}
	return limit, nil
}
func inFolder(id, folder string) bool { return folder == "" || strings.HasPrefix(id, folder+"/") }
func optionalText(path string) (string, error) {
	v, err := readTextFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	return v, err
}

type lineTexts struct {
	Source      string `json:"source"`
	Official    string `json:"official_subtitle,omitempty"`
	Translation string `json:"translation,omitempty"`
	Prepared    string `json:"prepared,omitempty"`
}

func (p *profile) texts(id string) (t lineTexts, err error) {
	if t.Source, err = p.sourceText(id); err != nil {
		return
	}
	t.Official = p.references.Russian(id, t.Source)
	if t.Translation, err = optionalText(p.file(p.Paths.TranslateText, id+".txt")); err != nil {
		return
	}
	t.Prepared, err = optionalText(p.file(p.Paths.DubText, id+".txt"))
	return
}

var searchMarks = strings.NewReplacer("+", "", "\u0301", "")

func searchText(text string) string { return searchMarks.Replace(strings.ToLower(text)) }
func (a dubbingMCP) search(ctx context.Context, in searchArg) (object, error) {
	limit, err := pagination(in.Offset, in.Limit)
	if err != nil {
		return nil, err
	}
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, err
	}
	q := searchText(strings.TrimSpace(in.Query))
	rows := []object{}
	total := 0
	for _, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !inFolder(l.ID, in.Folder) || in.Character != "" && !strings.EqualFold(in.Character, l.Character) ||
			in.Dubbed && p.Progress.Lines[l.ID].State != "ready" {
			continue
		}
		onPage := total >= in.Offset && len(rows) < limit
		t, match, err := p.searchLine(l, q, in.DubText, onPage)
		if err != nil {
			return nil, err
		}
		if !match {
			continue
		}
		if onPage {
			rows = append(rows, object{"id": l.ID, "character": l.Character, "texts": t, "saved_state": p.Progress.Lines[l.ID].State})
		}
		total++
	}
	return object{"total": total, "lines": rows}, nil
}

func (p *profile) searchLine(l lineSpec, query string, dubTextOnly, onPage bool) (lineTexts, bool, error) {
	if query == "" && !onPage {
		return lineTexts{}, true, nil
	}
	if dubTextOnly && query != "" {
		prepared, err := optionalText(p.file(p.Paths.DubText, l.ID+".txt"))
		match := strings.Contains(searchText(prepared), query)
		if err != nil || !match || !onPage {
			return lineTexts{}, match, err
		}
	}
	t, err := p.texts(l.ID)
	if dubTextOnly || query == "" {
		return t, true, err
	}
	hay := strings.Join([]string{l.ID, t.Source, t.Official, t.Translation, t.Prepared}, "\n")
	return t, strings.Contains(searchText(hay), query), err
}
func (p *profile) findLine(id string) (lineSpec, error) {
	for _, l := range p.Lines {
		if l.ID == id {
			return l, nil
		}
	}
	return lineSpec{}, fmt.Errorf("нет реплики %q", id)
}
func (a dubbingMCP) line(ctx context.Context, in lineArg) (object, error) {
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, err
	}
	l, err := p.findLine(in.ID)
	if err != nil {
		return nil, err
	}
	b, t, err := p.takeBasis(l)
	if err != nil {
		return nil, err
	}
	src := p.file(p.Paths.Original, l.ID+".wav")
	sec, err := clipDuration(ctx, src)
	if err != nil {
		return nil, err
	}
	s := p.inspectLine(l, p.Progress.Lines[l.ID])
	r := object{"id": l.ID, "character": l.Character, "texts": t, "state": s.State, "revision": signature(b), "original_wav": src, "duration_seconds": sec, "used_original": s.UseOriginal}
	if b.WAV != "" {
		r["current_wav"] = p.file(p.Paths.Translate, l.ID+".wav")
	}
	if s.Problem != "" {
		r["problem"] = s.Problem
	}
	if s.Words != "" && s.Words == textDigest([]byte(t.Prepared+"\n")) {
		r["spoken_text"] = t.Prepared
	}
	selected, err := modelOptions(ctx, in.Engine, "")
	if err != nil {
		return nil, err
	}
	if t.Prepared != "" {
		engine := engineFrom(selected)
		r["engine"] = engine.String()
		r["prepared_engine_text"] = engine.prompt(p.spokenText(t.Prepared), t.Translation)
	}
	takes, err := p.availableTakes(l.ID, b)
	if err != nil {
		return nil, err
	}
	r["takes"] = takes
	r["timelines"], err = p.lineTimelines(ctx, l.ID)
	return r, err
}
func (p *profile) lineTimelines(ctx context.Context, id string) ([]object, error) {
	rows := []object{}
	for _, f := range p.Package.Files {
		for sample, t := range f.Timelines {
			for _, c := range t.Clips {
				if c.Line == id {
					track, err := probe(ctx, p.file(p.Paths.Original, t.Original))
					if err != nil {
						return nil, err
					}
					rows = append(rows, object{"bank": f.Target, "sample": sample, "track": t.Original, "start_frame": c.Start, "end_frame": c.End, "source_start_frame": c.SourceStart,
						"start_seconds": float64(c.Start) / float64(track.Rate), "end_seconds": float64(c.End) / float64(track.Rate)})
				}
			}
		}
	}
	return rows, nil
}
func (a dubbingMCP) review(ctx context.Context, in reviewArg) (object, error) {
	limit, err := pagination(in.Offset, in.Limit)
	if err != nil {
		return nil, err
	}
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, err
	}
	if err = p.inspect(ctx); err != nil {
		return nil, err
	}
	items, err := p.reviewItems(ctx)
	if err != nil {
		return nil, err
	}
	rows := []object{}
	total := 0
	for _, v := range items {
		if !inFolder(v.line.ID, in.Folder) || v.speed < in.MinSpeed || in.WhisperOnly && v.delivery != unclearSpeech {
			continue
		}
		if total >= in.Offset && len(rows) < limit {
			rows = append(rows, object{"id": v.line.ID, "character": v.line.Character, "speed": v.speed, "reason": reviewReason(v.speed, v.delivery, v.timing)})
		}
		total++
	}
	return object{"total": total, "lines": rows}, nil
}
func readJSON(path string, dest any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dest)
}
func saveJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicWrite(path, b)
}

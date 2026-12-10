package dub

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

type startArg struct {
	redubArg
	Operation string `json:"operation" jsonschema:"build, characters, lora, lora-upgrade, text, stress, adapt, render_missing, render_folders, redub_folder, pack или subtitles"`
	Character string `json:"character,omitempty" jsonschema:"Персонаж для lora-upgrade; по умолчанию все"`
	AllGames  bool   `json:"all_games,omitempty" jsonschema:"Выполнить build или stress для всех профилей, сохранив задание в game"`
}
type variant struct {
	Engine  string `json:"engine" jsonschema:"omnivoice, spero-1, fish-s2-pro, voxcpm2, cosyvoice3, qwen3-tts или silero"`
	Text    string `json:"text,omitempty" jsonschema:"Текст с исправлениями или ударениями; по умолчанию текст профиля"`
	Whisper bool   `json:"whisper,omitempty"`
}
type compareArg struct {
	Game     string    `json:"game"`
	ID       string    `json:"id"`
	Device   string    `json:"device,omitempty"`
	Variants []variant `json:"variants" jsonschema:"От одной до шести проб в порядке сравнения"`
}
type jobRequest struct {
	Start    startArg
	ID       string
	Variants []variant
}
type takeResult struct {
	Prompt   string  `json:"engine_text,omitempty"`
	Take     string  `json:"take"`
	Engine   string  `json:"engine"`
	Spoken   string  `json:"spoken"`
	Revision string  `json:"revision"`
	WAV      string  `json:"wav"`
	Speed    float64 `json:"speed"`
}
type jobReport struct {
	Retries        int          `json:"retries"`
	LastRetry      string       `json:"last_retry,omitempty"`
	Job            string       `json:"job"`
	Game           string       `json:"game"`
	Operation      string       `json:"operation"`
	Folder         string       `json:"folder,omitempty"`
	Folders        []string     `json:"folders,omitempty"`
	ForceSynthesis bool         `json:"force_synthesis,omitempty"`
	ID             string       `json:"line_id,omitempty"`
	State          string       `json:"state"`
	Started        time.Time    `json:"started"`
	Updated        time.Time    `json:"updated"`
	Stage          string       `json:"stage,omitempty"`
	Item           string       `json:"item,omitempty"`
	Done           int          `json:"done"`
	Total          int          `json:"total"`
	LastSaved      string       `json:"last_saved_line,omitempty"`
	SavedAt        *time.Time   `json:"last_saved_at,omitempty"`
	Error          string       `json:"error,omitempty"`
	Recent         []string     `json:"recent,omitempty"`
	Takes          []takeResult `json:"takes,omitempty"`
	Journal        string       `json:"journal,omitempty"`
}

func modelOptions(ctx context.Context, engine, device string) (context.Context, error) {
	var args []string
	if engine != "" {
		args = append(args, "--tts", engine)
	}
	if device != "" {
		args = append(args, "--device", device)
	}
	ctx, _, err := deviceArgs(ctx, args)
	return ctx, err
}
func workerDevice(ctx context.Context, requested string) string {
	if requested != "" || !models.DeviceIsExplicit(ctx) {
		return requested
	}
	return map[models.Device]string{models.CPU: "cpu", models.GPU: "gpu", models.Hybrid: "hybrid", models.CosyAuto: "cosy-auto"}[models.DeviceFrom(ctx)]
}
func (a dubbingMCP) start(ctx context.Context, in startArg) (object, error) {
	if in.Engine == "" {
		in.Engine = engineFrom(ctx).id()
	}
	in.Device = workerDevice(ctx, in.Device)
	if in.Character != "" && in.Operation != improveStage {
		return nil, errors.New("character применяется только к lora-upgrade")
	}
	if in.AllGames && in.Operation != "build" && in.Operation != "stress" {
		return nil, errors.New("для всех игр доступны build и stress")
	}
	folders := in.Operation == "redub_folder" || in.Operation == "render_folders"
	if !folders && (in.Folders != nil || in.ForceSynthesis || in.Missing) {
		return nil, errors.New("folders, missing и force_synthesis применяются только к обработке директорий")
	}
	in.Missing = in.Operation == "render_folders"
	switch in.Operation {
	case "render_missing":
	case "redub_folder", "render_folders":
		_, _, dirs, err := a.folderSelection(in.redubArg)
		if err != nil {
			return nil, err
		}
		if in.Folder == "" {
			in.Folders = dirs
		}
	case "build", "pack", "subtitles", "characters", "lora", improveStage, "text", "stress", "adapt":
		if in.Folder != "" {
			return nil, errors.New("эта операция обрабатывает профиль целиком")
		}
	default:
		return nil, errors.New("неизвестная операция")
	}
	if in.Operation == "render_missing" && in.Folder != "" && !localPath(in.Folder) {
		return nil, errors.New("недопустимая директория")
	}
	selected, err := modelOptions(ctx, in.Engine, in.Device)
	if err != nil {
		return nil, err
	}
	if (in.Operation == "lora" || in.Operation == improveStage) && !engineFrom(selected).supportsLoRA() {
		return nil, fmt.Errorf("%s не поддерживает обучение LoRA", engineFrom(selected))
	}
	return a.launch(in.Game, jobRequest{Start: in})
}
func (a dubbingMCP) compare(ctx context.Context, in compareArg) (object, error) {
	in.Device = workerDevice(ctx, in.Device)
	if len(in.Variants) < 1 || len(in.Variants) > 6 {
		return nil, errors.New("укажите от одной до шести проб")
	}
	for _, v := range in.Variants {
		if v.Engine == "" || strings.ContainsAny(v.Text, "\r\n") {
			return nil, errors.New("укажите движок и однострочный текст пробы")
		}
		if _, err := modelOptions(ctx, v.Engine, in.Device); err != nil {
			return nil, err
		}
	}
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, err
	}
	if _, err = p.findLine(in.ID); err != nil {
		return nil, err
	}
	return a.launch(in.Game, jobRequest{Start: startArg{Operation: "compare", redubArg: redubArg{Game: in.Game, Device: in.Device}}, ID: in.ID, Variants: in.Variants})
}
func jobID() (string, error) {
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[:8], uint64(time.Now().UnixNano()))
	_, err := rand.Read(buf[8:])
	return hex.EncodeToString(buf[:]), err
}
func (a dubbingMCP) jobDir(in jobArg) (string, error) {
	root, err := a.root(in.Game)
	if err != nil {
		return "", err
	}
	if !hexID(in.Job, 32) {
		return "", errors.New("некорректный номер задания")
	}
	return filepath.Join(root, ".game-dubbing", "jobs", in.Job), nil
}
func (a dubbingMCP) launch(game string, req jobRequest) (object, error) {
	id, err := jobID()
	if err != nil {
		return nil, err
	}
	dir, err := a.jobDir(jobArg{game, id})
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			os.RemoveAll(dir)
		}
	}()
	alive, err := createJobLease(filepath.Join(dir, "alive"))
	if err != nil {
		return nil, err
	}
	defer alive.Close()
	now := time.Now()
	st := jobReport{Job: id, Game: game, Operation: req.Start.Operation, Folder: req.Start.Folder, ID: req.ID, State: "starting", Started: now, Updated: now}
	if req.Start.Operation == "redub_folder" || req.Start.Operation == "render_folders" {
		st.Folders, st.ForceSynthesis = req.Start.dirs(), req.Start.ForceSynthesis
	}
	if err = saveJSON(filepath.Join(dir, "request.json"), req); err != nil {
		return nil, err
	}
	if err = saveJSON(filepath.Join(dir, "status.json"), st); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "mcp-worker", a.games, game, id)
	if err = startJobProcess(cmd, alive); err != nil {
		return nil, err
	}
	started = true
	go cmd.Wait()
	return object{"game": game, "job": id}, nil
}
func jobState(dir string) (jobReport, error) {
	var st jobReport
	err := readJSON(filepath.Join(dir, "status.json"), &st)
	if err != nil {
		return st, err
	}
	if st.State != "starting" && st.State != "running" {
		return st, nil
	}
	held, err := jobLeaseHeld(filepath.Join(dir, "alive"))
	if err != nil {
		return st, err
	}
	if !held {
		// Процесс мог завершить запись результата между чтением JSON и захватом блокировки.
		if err = readJSON(filepath.Join(dir, "status.json"), &st); err != nil {
			return st, err
		}
		if st.State == "running" || st.State == "starting" {
			st.State = "interrupted"
			st.Error = "Рабочий процесс завершился до сохранения итога. Сохранённые реплики доступны для продолжения."
		}
	} else if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
		st.State = "stopping"
	}
	return st, nil
}
func (a dubbingMCP) jobs(ctx context.Context, in gameArg) (object, error) {
	root, err := a.root(in.Game)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(root, ".game-dubbing/jobs")
	dirs, err := os.ReadDir(base)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	rows := []jobReport{}
	for _, d := range slices.Backward(dirs) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !hexID(d.Name(), 32) || !d.IsDir() {
			continue
		}
		s, err := jobState(filepath.Join(base, d.Name()))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, s)
		if len(rows) == 30 {
			break
		}
	}
	return object{"jobs": rows}, nil
}
func (a dubbingMCP) status(ctx context.Context, in jobArg) (object, error) {
	dir, err := a.jobDir(in)
	if err != nil {
		return nil, err
	}
	st, err := jobState(dir)
	if err != nil {
		return nil, err
	}
	ram := ramUsage(readValue("/proc/meminfo"))
	gpu := readGPU(ctx)
	r := object{"job": st, "ram_available_mib": ram.available >> 20, "ram_used_mib": ram.used >> 20}
	if gpu.memory.total != 0 {
		r["gpu"] = gpu.name
		r["vram_used_mib"] = gpu.memory.used >> 20
		r["vram_available_mib"] = gpu.memory.available >> 20
	}
	return r, nil
}
func (a dubbingMCP) stop(ctx context.Context, in jobArg) (object, error) {
	dir, err := a.jobDir(in)
	if err != nil {
		return nil, err
	}
	st, err := jobState(dir)
	if err != nil {
		return nil, err
	}
	if st.State == "starting" || st.State == "running" {
		if err = atomicWrite(filepath.Join(dir, "stop"), nil); err != nil {
			return nil, err
		}
	}
	st, err = jobState(dir)
	return object{"job": st}, err
}

func (s *jobReport) observe(e activity.Event) {
	if e.Stage != "" {
		s.Stage, s.Item, s.Done, s.Total = e.Stage, e.Item, e.Done, e.Total
	}
	if e.Retry {
		s.Retries++
		s.LastRetry = e.Message
	}
	if e.Message != "" {
		message := e.Message
		if e.LoRA != nil {
			message += " · " + e.LoRA.String()
		}
		s.Recent = append(s.Recent, message)
		if len(s.Recent) > 15 {
			s.Recent = s.Recent[1:]
		}
	}
}
func (s *jobReport) saved(stage, id string, err error) {
	if err != nil {
		s.Error = err.Error()
		return
	}
	if stage == audioStage {
		now := time.Now()
		s.LastSaved = id
		s.SavedAt = &now
	}
}

func runMCPWorker(ctx context.Context, args []string) error {
	if len(args) != 3 {
		return errors.New("нужны каталог игр, профиль и номер задания")
	}
	a := dubbingMCP{args[0]}
	dir, err := a.jobDir(jobArg{args[1], args[2]})
	if err != nil {
		return err
	}
	alive, err := workerLease()
	if err != nil {
		return err
	}
	defer alive.Close()
	fi, err := alive.Stat()
	if err != nil {
		return err
	}
	want, err := os.Stat(filepath.Join(dir, "alive"))
	if err != nil {
		return err
	}
	if !os.SameFile(fi, want) {
		return errors.New("неверный дескриптор задания")
	}
	var req jobRequest
	var st jobReport
	if err = readJSON(filepath.Join(dir, "request.json"), &req); err != nil {
		return err
	}
	statusPath := filepath.Join(dir, "status.json")
	if err = readJSON(statusPath, &st); err != nil {
		return err
	}
	var mu sync.Mutex
	// Наблюдатели могут вызываться из горутин моделей. Сохраняем снимки не чаще раза в секунду.
	dirty := false
	update := func(fn func(*jobReport)) {
		mu.Lock()
		defer mu.Unlock()
		fn(&st)
		st.Updated = time.Now()
		dirty = true
	}
	st.State = "running"
	st.Journal = activity.JournalPath(ctx)
	if err = saveJSON(statusPath, st); err != nil {
		return err
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	joined := make(chan struct{})
	var once sync.Once
	checkStop := func() bool {
		_, err := os.Stat(filepath.Join(dir, "stop"))
		if err == nil {
			once.Do(func() { close(stop) })
			return true
		}
		return false
	}
	ctx = activity.WithGracefulStop(ctx, stop)
	ctx = activity.WithBoundaryCheck(ctx, checkStop)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		defer close(joined)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				checkStop()
				mu.Lock()
				if dirty {
					if err := saveJSON(statusPath, st); err != nil {
						cancel(err)
					}
					dirty = false
				}
				mu.Unlock()
			}
		}
	}()
	ctx = activity.Observe(ctx, func(e activity.Event) { update(func(s *jobReport) { s.observe(e) }) })
	ctx = activity.ObserveSaved(ctx, func(stage, id string, err error) { update(func(s *jobReport) { s.saved(stage, id, err) }) })
	root, _ := a.root(args[1])
	err = runJob(ctx, root, req, func(t takeResult) { update(func(s *jobReport) { s.Takes = append(s.Takes, t) }) })
	close(done)
	<-joined
	if context.Cause(ctx) != nil {
		err = errors.Join(err, context.Cause(ctx))
	}
	mu.Lock()
	defer mu.Unlock()
	st.State = "completed"
	st.Updated = time.Now()
	if activity.Canceled(err) {
		st.State = "stopped"
	} else if err != nil {
		st.State = "failed"
		st.Error = err.Error()
	}
	return errors.Join(err, saveJSON(statusPath, st))
}

func runJob(ctx context.Context, root string, r jobRequest, take func(takeResult)) error {
	if err := nextUnit(ctx); err != nil {
		return err
	}
	if r.Start.Operation == "compare" {
		return compareLine(ctx, root, r, take)
	}
	ctx, err := modelOptions(ctx, r.Start.Engine, r.Start.Device)
	if err != nil {
		return err
	}
	if r.Start.AllGames {
		return runAllGames(ctx, filepath.Dir(root), r.Start.Operation)
	}
	switch r.Start.Operation {
	case "redub_folder":
		return renderFolders(ctx, root, allPrepared, !r.Start.ForceSynthesis, r.Start.dirs()...)
	case "render_folders":
		return renderFolders(ctx, root, missingWAV, !r.Start.ForceSynthesis, r.Start.dirs()...)
	case improveStage:
		return improveGame(ctx, root, r.Start.Character)
	case "build", "pack", "subtitles", "characters", "lora", "text", "stress", "adapt":
		return processGame(ctx, root, r.Start.Operation, "")
	case "render_missing":
		return withRAM(ctx, func(ctx context.Context) error {
			return processProfileInFolder(ctx, root, "render", "", r.Start.Folder)
		})
	}
	return fmt.Errorf("неизвестная операция %q", r.Start.Operation)
}

package dub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

type prepareGameArg struct {
	AppID string `json:"app_id"`
}

func listPreparations(ctx context.Context, _ struct{}) (object, error) {
	list, err := availablePreparations(ctx)
	if err != nil {
		return nil, err
	}
	games := make([]object, 0, len(list.Games))
	for _, g := range list.Games {
		games = append(games, object{"app_id": g.ID, "name": g.Name, "profile": g.recipe.Profile})
	}
	return object{"games": games, "notes": list.Notes, "libraries": list.Libraries}, nil
}

func (a dubbingMCP) prepareGame(ctx context.Context, in prepareGameArg) (object, error) {
	list, err := availablePreparations(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range list.Games {
		if g.ID == in.AppID {
			ctx = activity.Observe(ctx, func(activity.Event) {})
			if err := g.prepare(ctx, a.games); err != nil {
				return nil, err
			}
			return object{"game": g.recipe.Profile}, nil
		}
	}
	return nil, fmt.Errorf("нет подходящей установленной игры %s", in.AppID)
}

func (a dubbingMCP) profileStatus(ctx context.Context, in gameArg) (object, error) {
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, err
	}
	folders := map[string]int{}
	for _, l := range p.Lines {
		if head, _, ok := strings.Cut(l.ID, "/"); ok {
			folders[head]++
		}
	}
	return object{
		"game": p.Game, "scope": p.Scope, "total": len(p.Lines), "translated": p.Progress.Translated,
		"adapted": p.Progress.Adapted, "dubbed": p.Progress.Dubbed, "archive": p.Progress.Archive,
		"characters": slices.Sorted(maps.Keys(p.Characters)), "folders": folders,
		"subtitles": p.Subtitles != nil, "tree_only": p.treeOnly(),
	}, ctx.Err()
}

type studioEngineArg struct {
	Engine string `json:"engine,omitempty"`
	Device string `json:"device,omitempty"`
}

func (a dubbingMCP) studioGames() ([]gameEntry, error) {
	dirs, err := os.ReadDir(a.games)
	if err != nil {
		return nil, err
	}
	var games []gameEntry
	for _, d := range dirs {
		root := filepath.Join(a.games, d.Name())
		if !profileDirectory(d) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, "spec.yaml")); os.IsNotExist(err) {
			continue
		}
		p, err := a.profile(d.Name())
		games = append(games, gameEntry{name: d.Name(), root: root, profile: p, err: err})
	}
	return games, nil
}

func (a dubbingMCP) engines(ctx context.Context, in studioEngineArg) (object, error) {
	games, err := a.studioGames()
	if err != nil {
		return nil, err
	}
	rows := make([]object, 0, len(engineChoices))
	for _, engine := range engineChoices {
		selected, err := modelOptions(models.CheckFilePresence(ctx), engine.id(), in.Device)
		if err != nil {
			return nil, err
		}
		files, diskErr := models.HasEngineFiles(engine.id())
		ready := files && len(ttsRequirements(selected).missing(speech|training)) == 0
		if engine == sileroTTS {
			ready = ready && models.VoiceConversionPresent()
		}
		weights := 0
		for _, g := range games {
			if g.profile == nil {
				continue
			}
			list, err := profileAdapters(g.profile, engine, false)
			if err != nil {
				diskErr = errors.Join(diskErr, err)
				continue
			}
			weights += list.weights
		}
		row := object{"id": engine.id(), "name": engine.String(), "ready": ready, "files": files, "lora": weights, "lora_supported": engine.supportsLoRA()}
		if diskErr != nil {
			row["error"] = diskErr.Error()
		}
		rows = append(rows, row)
	}
	return object{"engines": rows}, ctx.Err()
}

func studioInstallPlan(ctx context.Context, in studioEngineArg) (context.Context, environment, []installStep, error) {
	selected, err := modelOptions(ctx, in.Engine, in.Device)
	if err != nil {
		return ctx, nil, nil, err
	}
	env, err := environmentStatus(selected)
	if err != nil {
		return selected, nil, nil, err
	}
	steps, err := installPlan(env.missing(everything))
	return selected, env, steps, err
}

func getEnvironment(ctx context.Context, in studioEngineArg) (object, error) {
	selected, env, steps, planErr := studioInstallPlan(ctx, in)
	if env == nil && planErr != nil {
		return nil, planErr
	}
	rows := make([]object, 0, len(env))
	for _, item := range env {
		rows = append(rows, object{"name": item.name, "ready": item.ready})
	}
	plan := make([]string, 0, len(steps))
	for _, step := range steps {
		plan = append(plan, step.label)
	}
	result := object{"requirements": rows, "plan": plan, "device": models.DeviceFrom(selected).String()}
	if planErr != nil {
		result["plan_error"] = planErr.Error()
	}
	return result, nil
}

type installEnvironmentArg struct {
	studioEngineArg
	Plan []string `json:"plan" jsonschema:"Подтверждённый план из get_environment"`
}

func installEnvironment(ctx context.Context, in installEnvironmentArg) (object, error) {
	selected, _, steps, err := studioInstallPlan(ctx, in.studioEngineArg)
	if err != nil {
		return nil, err
	}
	if len(steps) != len(in.Plan) {
		return nil, errors.New("план изменился, повторите проверку окружения")
	}
	for i, step := range steps {
		if step.label != in.Plan[i] {
			return nil, errors.New("план изменился, повторите проверку окружения")
		}
	}
	selected = activity.Observe(selected, func(activity.Event) {})
	selected = context.WithValue(selected, terminalKey{}, func(cmd *exec.Cmd) error {
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		return cmd.Run()
	})
	if err := runInstall(selected, steps); err != nil {
		return nil, err
	}
	return object{"installed": len(steps)}, nil
}

type deleteEngineArg struct {
	Engine   string `json:"engine"`
	Files    bool   `json:"files,omitempty"`
	Adapters bool   `json:"adapters,omitempty"`
	Confirm  bool   `json:"confirm,omitempty"`
}

func (a dubbingMCP) deleteEngine(ctx context.Context, in deleteEngineArg) (object, error) {
	if !in.Confirm || in.Engine == "" || !in.Files && !in.Adapters {
		return nil, errors.New("укажите движок, данные и подтверждение удаления")
	}
	ctx, err := modelOptions(ctx, in.Engine, "")
	if err != nil {
		return nil, err
	}
	games, err := a.studioGames()
	if err != nil {
		return nil, err
	}
	if err = removeEngineData(ctx, games, engineFrom(ctx), in.Files, in.Adapters); err != nil {
		return nil, err
	}
	return object{"engine": in.Engine}, nil
}

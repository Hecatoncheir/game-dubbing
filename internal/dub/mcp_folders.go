package dub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
)

type redubArg struct {
	Game           string   `json:"game"`
	Folder         string   `json:"folder,omitempty" jsonschema:"Одна директория вместо folders"`
	Folders        []string `json:"folders,omitempty" jsonschema:"Директории относительно каталога подготовленных TXT. Точка означает весь каталог"`
	ForceSynthesis bool     `json:"force_synthesis,omitempty" jsonschema:"Озвучить заново без копирования готовых дублей"`
	Engine         string   `json:"engine,omitempty" jsonschema:"omnivoice, spero-1, fish-s2-pro, voxcpm2, cosyvoice3, qwen3-tts или silero"`
	Device         string   `json:"device,omitempty" jsonschema:"cosy-auto, hybrid, cpu или gpu"`
	Missing        bool     `json:"missing,omitempty" jsonschema:"Оценить только реплики без готового WAV"`
}

type folderListArg struct {
	Game    string `json:"game"`
	Parent  string `json:"parent,omitempty" jsonschema:"Относительная директория, по умолчанию корень подготовленных TXT"`
	Missing bool   `json:"missing,omitempty" jsonschema:"Показать только реплики без готового WAV"`
}

func scopeForFolders(missing bool) folderScope {
	if missing {
		return missingWAV
	}
	return allPrepared
}

func (a dubbingMCP) listDubFolders(ctx context.Context, in folderListArg) (object, error) {
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, err
	}
	tree, err := p.dubFolders(scopeForFolders(in.Missing))
	if err != nil {
		return nil, err
	}
	parent := in.Parent
	if parent == "" {
		parent = "."
	}
	node := tree.dirs[parent]
	if node == nil {
		return nil, fmt.Errorf("директория %q отсутствует в каталоге подготовленных текстов", parent)
	}
	rows := make([]object, 0, len(node.children))
	for _, dir := range node.children {
		child := tree.dirs[dir]
		rows = append(rows, object{"folder": dir, "total": child.count, "has_children": len(child.children) > 0,
			"lines": child.progress.total, "translated": child.progress.translated, "dubbed": child.progress.wav})
	}
	return object{"parent": parent, "total": node.count, "folders": rows}, ctx.Err()
}

func (in redubArg) dirs() []string {
	if in.Folder != "" {
		return []string{in.Folder}
	}
	return in.Folders
}

// Приводим произвольный порядок и пересечения к очереди, которую создаёт CLI.
func (tree *dubFolders) selection(dirs []string) ([]string, error) {
	if len(dirs) == 0 {
		return nil, errors.New("укажите folder или непустой список folders")
	}
	selected := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		if dir != "." && !localPath(dir) {
			return nil, fmt.Errorf("недопустимая директория %q", dir)
		}
		if node := tree.dirs[dir]; node == nil || node.count == 0 {
			return nil, fmt.Errorf("в директории %q нет подготовленных TXT для реплик профиля", dir)
		}
		selected[dir] = true
	}
	if selected["."] {
		return []string{"."}, nil
	}
	for dir := range selected {
		for parent := path.Dir(dir); parent != "."; parent = path.Dir(parent) {
			if selected[parent] {
				delete(selected, dir)
				break
			}
		}
	}
	return slices.Sorted(maps.Keys(selected)), nil
}

func (a dubbingMCP) folderSelection(in redubArg) (*profile, *dubFolders, []string, error) {
	if in.Folder != "" && in.Folders != nil {
		return nil, nil, nil, errors.New("укажите только одно из полей folder и folders")
	}
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, nil, nil, err
	}
	tree, err := p.dubFolders(scopeForFolders(in.Missing))
	if err != nil {
		return nil, nil, nil, err
	}
	dirs, err := tree.selection(in.dirs())
	return p, tree, dirs, err
}

func (a dubbingMCP) estimateRedub(ctx context.Context, in redubArg) (object, error) {
	ctx, err := modelOptions(ctx, in.Engine, in.Device)
	if err != nil {
		return nil, err
	}
	p, tree, dirs, err := a.folderSelection(in)
	if err != nil {
		return nil, err
	}
	n, err := p.estimateFolders(ctx, tree, dirs, !in.ForceSynthesis, nil)
	if err != nil {
		return nil, err
	}
	return object{"game": in.Game, "folders": dirs, "force_synthesis": in.ForceSynthesis,
		"total": n.copied + n.kept + n.synth + n.resumed + n.unavailable,
		"copy":  n.copied, "keep": n.kept, "synthesize": n.synth, "resumed": n.resumed, "unavailable": n.unavailable}, nil
}

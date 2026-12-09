package models

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type speechPackage struct {
	repo, revision             string
	requirements, distribution string
	imports, modules           string
	weights                    []modelAsset
	paths                      func(context.Context) (*CosyRuntime, error)
}

func (pkg speechPackage) envReady(ctx context.Context, c *CosyRuntime) bool {
	marker, err := os.ReadFile(filepath.Join(c.env, "ready"))
	if err != nil || string(marker) != pkg.requirements+pkg.distribution {
		return false
	}
	args := []string{"-I", "-c", "import importlib.util as u,sys; sys.exit(not all(u.find_spec(n) for n in sys.argv[1:]))"}
	return exec.CommandContext(ctx, filepath.Join(c.env, "bin/python"), append(args, strings.Fields(pkg.modules)...)...).Run() == nil
}

func (pkg speechPackage) status(ctx context.Context) (bool, bool) {
	c, err := pkg.paths(ctx)
	if err != nil {
		return false, false
	}
	ready := pkg.envReady(ctx, c)
	for _, a := range pkg.weights {
		if !modelWeightReady(ctx, filepath.Join(c.root, "weights", a.name), a.hash) {
			return ready, false
		}
	}
	return ready, true
}

func (pkg speechPackage) installEnv(ctx context.Context, c *CosyRuntime) error {
	if pkg.envReady(ctx, c) {
		return nil
	}
	return installModelDir(ctx, c.env, func(tmp string) error {
		if err := modelCommand(ctx, nil, "uv", "venv", "--relocatable", "--python", "3.12", tmp); err != nil {
			return err
		}
		py := filepath.Join(tmp, "bin/python")
		req := filepath.Join(tmp, "requirements.txt")
		if err := os.WriteFile(req, []byte(pkg.requirements), 0600); err != nil {
			return err
		}
		backend := "cpu"
		if DeviceFrom(ctx).Speech() == GPU {
			backend = "cu128"
		}
		if err := modelCommand(ctx, nil, "uv", "pip", "install", "--python", py, "--torch-backend", backend, "-r", req); err != nil {
			return err
		}
		// Ставим только библиотеки для локального синтеза и обучения.
		if err := modelCommand(ctx, nil, "uv", "pip", "install", "--python", py, "--no-deps", pkg.distribution); err != nil {
			return err
		}
		if err := modelCommand(ctx, c.vars(), py, "-c", pkg.imports); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(tmp, "ready"), []byte(pkg.requirements+pkg.distribution), 0600)
	})
}

func (pkg speechPackage) prepare(ctx context.Context) (*CosyRuntime, error) {
	c, err := pkg.paths(ctx)
	if err != nil {
		return nil, err
	}
	lock, err := lockModelInstall(ctx, c.root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := pkg.installEnv(ctx, c); err != nil {
		return nil, err
	}
	dir := filepath.Join(c.root, "weights")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	hub := os.Getenv("HF_HUB_CACHE")
	if hub == "" {
		home := os.Getenv("HF_HOME")
		if home == "" {
			cache, _ := os.UserCacheDir()
			home = filepath.Join(cache, "huggingface")
		}
		hub = filepath.Join(home, "hub")
	}
	snapshot := filepath.Join(hub, "models--"+strings.ReplaceAll(pkg.repo, "/", "--"), "snapshots", pkg.revision)
	for _, a := range pkg.weights {
		path := filepath.Join(dir, a.name)
		if modelWeightReady(ctx, path, a.hash) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return nil, err
		}
		if original, err := filepath.EvalSymlinks(filepath.Join(snapshot, a.name)); err == nil && modelWeightReady(ctx, original, a.hash) && os.Link(original, path) == nil {
			continue
		}
		if err := prepare(ctx, dir, bundle{"https://huggingface.co/" + pkg.repo + "/resolve/" + pkg.revision + "/" + a.name, []artifact{{a.name, "", a.hash}}}); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Package poe2 читает локальные ресурсы первого акта и строит отдельный архив с дублями.
package poe2

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	Format     = "poe2-act1"
	IndexPath  = "Bundles2/_.index.bin"
	bundleName = "Streaming/Folders/audio/dialogue/4.0/poe2_act1_ru"
	VoicePath  = "Bundles2/" + bundleName + ".bundle.bin"
	blockSize  = 1 << 18
)

//go:embed decode.mjs
var decoder string

var le = binary.LittleEndian

// Путь задаётся пользователем, никогда не берётся из профиля или инструкции игры.
func Module() (string, error) {
	if _, err := exec.LookPath("node"); err != nil {
		return "", fmt.Errorf("для Bundles2 нужен Node.js")
	}
	name := os.Getenv("GAME_DUBBING_OOZ")
	if name == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "game-dubbing", "poe2-ooz.path"))
		name = strings.TrimSpace(string(raw))
	}
	info, err := os.Stat(name)
	if !filepath.IsAbs(name) || err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("задайте GAME_DUBBING_OOZ — абсолютный путь к ooz-wasm/index.js")
	}
	return name, nil
}

type segment struct{ ID, Start, Size int }
type requests map[string][]segment

func decode(ctx context.Context, game, tmp string, groups requests) (string, error) {
	module, err := Module()
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(groups)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "node", "--input-type=module", "-e", decoder, module, filepath.Join(game, "Bundles2"), tmp)
	cmd.Stdin = bytes.NewReader(payload)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	hash, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("чтение Bundles2: %w · %s", err, strings.TrimSpace(diagnostic.String()))
	}
	return string(hash), nil
}

type Index struct {
	Hash           string
	data           []byte
	names          []string
	records, count int
}

func Open(ctx context.Context, game, tmp string) (*Index, error) {
	hash, err := decode(ctx, game, tmp, requests{"_.index.bin": {{ID: -1}}})
	if err != nil {
		return nil, err
	}
	name := filepath.Join(tmp, "-1")
	defer os.Remove(name)
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return parseIndex(b, hash)
}

func parseIndex(b []byte, hash string) (*Index, error) {
	bad := fmt.Errorf("неверная структура индекса Bundles2")
	if len(b) < 8 {
		return nil, bad
	}
	x := &Index{data: b, Hash: hash}
	pos := 4
	for range le.Uint32(b) {
		if len(b)-pos < 8 {
			return nil, bad
		}
		n := int(le.Uint32(b[pos:]))
		if n < 1 || n > len(b)-pos-8 {
			return nil, bad
		}
		name := string(b[pos+4 : pos+4+n])
		if name == bundleName {
			return nil, fmt.Errorf("этот индекс уже содержит дубляж, нужен исходный индекс Steam")
		}
		x.names = append(x.names, name)
		pos += 8 + n
	}
	if len(b)-pos < 4 {
		return nil, bad
	}
	x.records = pos + 4
	x.count = int(le.Uint32(b[pos:]))
	if x.count < 1 || x.count > (len(b)-x.records)/20 {
		return nil, bad
	}
	return x, nil
}

// MurmurHash64A для виртуальных путей клиента.
func key(name string) uint64 {
	b := []byte(strings.ToLower(name))
	const m uint64 = 0xc6a4a7935bd1e995
	h := 0x1337b33f ^ (uint64(len(b)) * m)
	for len(b) >= 8 {
		k := le.Uint64(b) * m
		h = (h ^ ((k ^ (k >> 47)) * m)) * m
		b = b[8:]
	}
	for i, c := range b {
		h ^= uint64(c) << (8 * i)
	}
	if len(b) > 0 {
		h *= m
	}
	h = (h ^ (h >> 47)) * m
	return h ^ (h >> 47)
}

func (x *Index) locate(paths []string) ([]int, error) {
	wanted := make(map[uint64]int, len(paths))
	for i, p := range paths {
		wanted[key(p)] = i
	}
	if len(wanted) != len(paths) {
		return nil, fmt.Errorf("повторный путь Bundles2")
	}
	offsets := make([]int, len(paths))
	for i := range x.count {
		off := x.records + 20*i
		if id, ok := wanted[le.Uint64(x.data[off:])]; ok {
			if offsets[id] != 0 {
				return nil, fmt.Errorf("повторная запись %s", paths[id])
			}
			offsets[id] = off
		}
	}
	return offsets, nil
}

// Extract сохраняет только запрошенные данные под номерами из paths.
func (x *Index) Extract(ctx context.Context, game, tmp string, paths []string) error {
	offsets, err := x.locate(paths)
	if err != nil {
		return err
	}
	groups := requests{}
	for i, off := range offsets {
		if off == 0 {
			continue
		}
		record := x.data[off+8:]
		id := int(le.Uint32(record))
		size := int(le.Uint32(record[8:]))
		if id >= len(x.names) || size == 0 || size > 64<<20 {
			return fmt.Errorf("повреждена запись %s", paths[i])
		}
		file := x.names[id] + ".bundle.bin"
		groups[file] = append(groups[file], segment{i, int(le.Uint32(record[4:])), size})
	}
	_, err = decode(ctx, game, tmp, groups)
	return err
}

// Новый архив добавляется после существующих имён. Номера старых архивов,
// хеши путей и таблица директорий остаются неизменными.
func (x *Index) Redirect(paths []string, sizes []int) ([]byte, error) {
	if len(paths) == 0 || len(paths) != len(sizes) {
		return nil, fmt.Errorf("некорректный список замен")
	}
	offsets, err := x.locate(paths)
	if err != nil {
		return nil, err
	}
	const extra = 8 + len(bundleName)
	insert := x.records - 4
	b := make([]byte, len(x.data)+extra)
	copy(b, x.data[:insert])
	copy(b[insert+extra:], x.data[insert:])
	le.PutUint32(b, uint32(len(x.names)+1))
	le.PutUint32(b[insert:], uint32(len(bundleName)))
	copy(b[insert+4:], bundleName)
	total := 0
	for i, off := range offsets {
		if off == 0 || sizes[i] <= 0 || sizes[i] > (512<<20)-total {
			return nil, fmt.Errorf("невозможно заменить %s", paths[i])
		}
		rec := b[off+extra+8:]
		le.PutUint32(rec, uint32(len(x.names)))
		le.PutUint32(rec[4:], uint32(total))
		le.PutUint32(rec[8:], uint32(sizes[i]))
		total += sizes[i]
	}
	le.PutUint32(b[insert+extra-4:], uint32(total))
	return b, nil
}

// WriteBundle пишет блоки Oodle без сжатия. Сжатие выполняет внешний ZIP.
func WriteBundle(w io.Writer, raw []byte, index bool) error {
	if len(raw) == 0 || len(raw) > 512<<20 {
		return fmt.Errorf("неверный размер Bundles2")
	}
	count := (len(raw) + blockSize - 1) / blockSize
	header := make([]byte, 60+4*count)
	codec, block := uint32(9), byte(10)
	if index {
		codec, block = 12, 6
	}
	size := uint32(len(raw))
	packed := size + 2*uint32(count)
	for i, v := range []uint32{size, packed, uint32(len(header) - 12), codec, 1, size, 0, packed, 0, uint32(count), blockSize} {
		le.PutUint32(header[4*i:], v)
	}
	for i := range count {
		le.PutUint32(header[60+4*i:], uint32(min(blockSize, len(raw)-i*blockSize)+2))
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	for len(raw) > 0 {
		n := min(len(raw), blockSize)
		if _, err := w.Write([]byte{0xcc, block}); err != nil {
			return err
		}
		if _, err := w.Write(raw[:n]); err != nil {
			return err
		}
		raw = raw[n:]
	}
	return nil
}

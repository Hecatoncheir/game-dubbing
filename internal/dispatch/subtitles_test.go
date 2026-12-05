package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeKeepsEditedTextAndSeparateShots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "episode-06.tsv")
	a := row{"Sequencer", "shot_a", "a12345", "Chase", "0", "20", "120", "1", "Keep up.", "Держись."}
	if n, err := mergeTable(path, []row{a}); err != nil || n != 1 {
		t.Fatalf("первая запись: %d, %v", n, err)
	}
	a[9] = "Новый вариант"
	b := a
	b[1] = "shot_b"
	if n, err := mergeTable(path, []row{a, b}); err != nil || n != 1 {
		t.Fatalf("добавление ветви: %d, %v", n, err)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(want), "Держись.") != 1 || strings.Count(string(want), "Новый вариант") != 1 {
		t.Fatal("перевод существующей строки изменился")
	}
	if n, err := mergeTable(path, []row{a, b}); err != nil || n != 0 {
		t.Fatalf("повторный импорт: %d, %v", n, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(want) {
		t.Fatal("повторный импорт изменил файл")
	}
}

func TestAmbiguousShortID(t *testing.T) {
	a := line{"Line_A_a12345", "a12345", "A", "Go", "Иди"}
	b := line{"Line_B_a12345", "a12345", "B", "Stop", "Стой"}
	for _, pair := range [][]catalog{{{a.ref: a}, {b.ref: b}}, {{b.ref: b}, {a.ref: a}}} {
		index := indexIDs(pair)
		if index[a.id].ref != "" {
			t.Fatal("у неоднозначного ключа выбран перевод")
		}
	}
}

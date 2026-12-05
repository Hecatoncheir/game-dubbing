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

func TestReferencesUseExactLineAndScene(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "episode-05.tsv")
	rows := []row{
		{"FMOD", "episode-05/bank/voice", "a12345", "A", "", "", "", "1", "Come on!", "Давай!"},
		{"Sequencer", "LS_SDN_EP05_SQ0100a", "a12345", "A", "0", "20", "120", "1", "Come on!", "Брось!"},
		{"Sequencer", "LS_SDN_EP05_SQ0100b", "a12345", "A", "0", "20", "120", "0", "Come on!", "Брось!"},
		{"Sequencer", "LS_SDN_EP05_SQ0100c", "a12345", "A", "0", "20", "120", "1", "Come on!", "Пойдём!"},
		{"Sequencer", "LS_SDN_EP05_SQ0100c", "a12345", "A", "30", "50", "120", "1", "Come on!", "Да ладно!"},
	}
	if _, err := mergeTable(path, rows); err != nil {
		t.Fatal(err)
	}
	refs, err := ReadReferences(d, []int{5, 6})
	if err != nil {
		t.Fatal(err)
	}
	if refs["episode-05/bank/voice"].Russian != "Давай!" || refs["episode-05/cinema-lines/a12345/0100a"].Russian != "Брось!" || refs["episode-05/cinema-lines/a12345/0100b"].Russian != "" || refs["episode-05/cinema-lines/a12345/0100c"].Russian != "" {
		t.Fatal(refs)
	}
	for _, tc := range []struct{ id, en, want string }{
		{"episode-05/cinema-lines/a12345/0100a-1234abcf", "Come on!", "Брось!"},
		{"episode-05/cinema-lines/a12345/0100a-1234abcf", "Hold on!", ""},
		{"episode-05/cinema-lines/a12345/0100c-1234abcf", "", ""},
		{"episode-05/bank/voice-1234abcf", "", ""},
		{"episode-05/bank/voice", "", "Давай!"},
	} {
		if got := refs.Russian(tc.id, tc.en); got != tc.want {
			t.Errorf("%s: получено %q, ожидалось %q", tc.id, got, tc.want)
		}
	}
}

func TestForeignEpisodeSampleRequiresEvidence(t *testing.T) {
	other := line{"Line_Robert_cf091c", "cf091c", "Robert", "I didn't see that there.", "Я даже не заметил."}
	byID := map[string]line{other.id: other}
	for _, tc := range []struct {
		original              string
		local, explicit, want bool
	}{
		{"Come on, stay focused.", false, false, false},
		{"Come on, stay focused.", false, true, false},
		{"", false, false, false},
		{other.en, false, false, true},
		{"", false, true, true},
		{"", true, false, true},
	} {
		own := catalog{}
		if tc.local {
			own[other.ref] = other
		}
		sample := Sample{Line: "episode-05/Ep105Barks/cf091c", Key: "cf091c", Original: tc.original, Explicit: tc.explicit}
		rows, _, err := sampleRows(byID, own, []Sample{sample})
		if err != nil || (len(rows) != 0) != tc.want {
			t.Errorf("%+v: строки %v, ошибка %v", tc, rows, err)
		}
	}
}

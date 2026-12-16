package poe2

import (
	"bytes"
	"strings"
	"testing"
)

func testIndex(names ...string) []byte {
	raw := le.AppendUint32(nil, 1)
	raw = le.AppendUint32(raw, 3)
	raw = append(raw, "old"...)
	raw = le.AppendUint32(raw, 1000)
	raw = le.AppendUint32(raw, uint32(len(names)))
	for i, p := range names {
		raw = le.AppendUint64(raw, key(p))
		raw = le.AppendUint32(raw, 0)
		raw = le.AppendUint32(raw, uint32(100*i))
		raw = le.AppendUint32(raw, 100)
	}
	return append(raw, "tail"...)
}

func TestRedirect(t *testing.T) {
	if key("Audio/Dialogue/4.0/NPC/Part1/Act1/Samuel/Samuel_01_01.ogg") != 0x57726ab43eb4be75 {
		t.Fatal("неверный хеш пути")
	}
	raw := testIndex("first", "keep", "last")
	x, err := parseIndex(raw, "test")
	if err != nil {
		t.Fatal(err)
	}
	b, err := x.Redirect([]string{"last", "first"}, []int{17, 26})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, testIndex("first", "keep", "last")) {
		t.Fatal("изменился исходный индекс")
	}
	insert := x.records - 4
	records := x.records + 8 + len(bundleName)
	if le.Uint32(b) != 2 || string(b[insert+4:records-8]) != bundleName || le.Uint32(b[records-8:]) != 43 || le.Uint32(b[records-4:]) != 3 {
		t.Fatal("неверный каталог архивов")
	}
	if !bytes.Equal(b[records+20:records+40], raw[x.records+20:x.records+40]) || !bytes.HasSuffix(b, []byte("tail")) {
		t.Fatal("изменены посторонние данные")
	}
	for i, want := range map[int][3]uint32{0: {1, 17, 26}, 2: {1, 0, 17}} {
		r := b[records+20*i:]
		if le.Uint64(r) != le.Uint64(raw[x.records+20*i:]) || [3]uint32{le.Uint32(r[8:]), le.Uint32(r[12:]), le.Uint32(r[16:])} != want {
			t.Fatal("неверное назначение", i)
		}
	}
	if _, err = parseIndex(b, ""); err == nil {
		t.Fatal("повторная упаковка модифицированного индекса")
	}
	for _, p := range [][]string{{"first", "FIRST"}, {"missing"}, {"first"}} {
		if _, err = x.Redirect(p, make([]int, len(p))); err == nil {
			t.Fatal(p)
		}
	}
	for i := 0; i < len(raw)-4; i++ {
		if _, err = parseIndex(raw[:i], ""); err == nil {
			t.Fatal("принят обрезанный индекс", i)
		}
	}
}

func TestBundleHeader(t *testing.T) {
	for _, index := range []bool{false, true} {
		var result bytes.Buffer
		input := bytes.Repeat([]byte{77}, blockSize+17)
		if err := WriteBundle(&result, input, index); err != nil {
			t.Fatal(err)
		}
		b := result.Bytes()
		if int(le.Uint32(b)) != len(input) || int(le.Uint32(b[4:])) != len(input)+4 || le.Uint32(b[8:]) != 56 || le.Uint32(b[36:]) != 2 || le.Uint32(b[40:]) != blockSize || le.Uint32(b[60:]) != blockSize+2 || le.Uint32(b[64:]) != 19 {
			t.Fatal("ошибка заголовка")
		}
		kind := byte(10)
		if index {
			kind = 6
		}
		for _, off := range []int{68, 70 + blockSize} {
			if !bytes.Equal(b[off:off+2], []byte{0xcc, kind}) {
				t.Fatal("ошибка блока")
			}
		}
		if !bytes.Equal(b[70:70+blockSize], input[:blockSize]) || !bytes.Equal(b[72+blockSize:], input[blockSize:]) {
			t.Fatal("повреждены данные")
		}
	}
}

func TestDialogue(t *testing.T) {
	first := prefix + "npc/part1/act1/someone/test.ogg"
	second := strings.Replace(first, "test.", "second.", 1)
	lines := map[string]Line{}
	addParts(lines, "Intro", []string{first, second}, "Hello<continue>Yes", "<if:MS>{Привет, <i>{друг}!}<elif:FS>{Привет, подруга!}<continue>Да")
	if l := lines[first]; l.ID != "act-01/npc/someone/test" || l.Russian != "Привет, друг!" || l.Female != "Привет, подруга!" || l.Review != "" {
		t.Fatal(l)
	}
	if l := lines[second]; l.Russian != "Да" || l.English != "Yes" || l.Female != "" {
		t.Fatal(l)
	}
	addParts(lines, "Conflict", []string{first}, "Hi", "Здравствуй")
	if lines[first].Review == "" {
		t.Fatal("не выявлен конфликт")
	}
	addParts(lines, "More", []string{second}, "Ok<continue>Yes", "Хорошо")
	if lines[second].Review == "" {
		t.Fatal("не замечено лишнее продолжение")
	}
	if firstAct(prefix+"characters/dex/ranger/ranger_convo/ranger_a1_01.ogg", "AlvaA4") || firstAct(prefix+"npc/part1/act2/someone/test.ogg", "Intro") || ValidPath(prefix+"npc/../secret.ogg") {
		t.Fatal("неверный отбор первого акта")
	}
}

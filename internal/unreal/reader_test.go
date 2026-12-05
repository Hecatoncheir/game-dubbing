package unreal

import "testing"

func TestStringAndFrameRange(t *testing.T) {
	r := reader{b: []byte{0xfe, 0xff, 0xff, 0xff, 0x2f, 4, 0, 0}}
	if s := r.str(); s != "Я" || r.err != nil {
		t.Fatalf("строка UTF-16: %q, %v", s, r.err)
	}
	lo, hi, err := frameRange([]byte{1, 20, 0, 0, 0, 0, 30, 0, 0, 0})
	if err != nil || lo != 20 || hi != 30 {
		t.Fatal(lo, hi, err)
	}
	lo, hi, err = frameRange([]byte{0, 20, 0, 0, 0, 1, 30, 0, 0, 0})
	if err != nil || lo != 21 || hi != 31 {
		t.Fatal(lo, hi, err)
	}
	if _, _, err = frameRange(make([]byte, 2)); err == nil {
		t.Fatal("принят неполный диапазон")
	}
}

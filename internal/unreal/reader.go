// Package unreal читает двоичные ресурсы Unreal Engine, используемые при импорте субтитров.
package unreal

import (
	"encoding/binary"
	"fmt"
	"unicode/utf16"
)

var le = binary.LittleEndian

// После первой ошибки курсор перестаёт читать данные.
type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b) {
		r.err = fmt.Errorf("неполный ресурс Unreal")
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}
func (r *reader) i32() int {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return int(int32(le.Uint32(b)))
}
func (r *reader) count(minSize int) int {
	n := r.i32()
	if n < 0 || n > len(r.b)/minSize {
		r.err = fmt.Errorf("некорректное число записей")
		return 0
	}
	return n
}
func (r *reader) str() string {
	n := r.i32()
	if n == 0 {
		return ""
	}
	if n > 0 {
		b := r.take(n)
		if b == nil {
			return ""
		}
		if b[n-1] != 0 {
			r.err = fmt.Errorf("строка без завершающего нуля")
			return ""
		}
		return string(b[:n-1])
	}
	b := r.take(-n * 2)
	if b == nil {
		return ""
	}
	if le.Uint16(b[len(b)-2:]) != 0 {
		r.err = fmt.Errorf("некорректная строка UTF-16")
		return ""
	}
	u := make([]uint16, -n-1)
	for i := range u {
		u[i] = le.Uint16(b[i*2:])
	}
	return string(utf16.Decode(u))
}

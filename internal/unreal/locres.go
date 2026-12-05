package unreal

import (
	"bytes"
	"fmt"
)

// Localization читает указанное пространство имён из LocRes версии Optimized CityHash64 UTF16 (3).
func Localization(data []byte, namespace string) (map[string]string, error) {
	magic := []byte{0x0e, 0x14, 0x74, 0x75, 0x67, 0x4a, 0x03, 0xfc, 0x4a, 0x15, 0x90, 0x9d, 0xc3, 0x37, 0x7f, 0x1b}
	if len(data) < 33 || !bytes.Equal(data[:16], magic) || data[16] != 3 {
		return nil, fmt.Errorf("нужен файл .locres версии 3")
	}
	off := le.Uint64(data[17:])
	if off < 33 || off > uint64(len(data)) {
		return nil, fmt.Errorf("неверное смещение строк .locres")
	}
	poolReader := reader{b: data[off:]}
	pool := make([]string, poolReader.count(8))
	for i := range pool {
		pool[i] = poolReader.str()
		poolReader.take(4)
	}
	if poolReader.err != nil {
		return nil, poolReader.err
	}
	r := reader{b: data[29:off]}
	out := map[string]string{}
	for range r.count(12) {
		r.take(4)
		ns := r.str()
		for range r.count(16) {
			r.take(4)
			key := r.str()
			r.take(4)
			index := r.i32()
			if index < 0 || index >= len(pool) {
				return nil, fmt.Errorf("неверная ссылка на строку .locres")
			}
			if ns == namespace {
				out[key] = pool[index]
			}
		}
	}
	return out, r.err
}

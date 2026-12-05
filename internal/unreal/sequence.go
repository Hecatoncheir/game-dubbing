package unreal

import "fmt"

type Cue struct {
	Reference  string
	Start, End int
}
type Sequence struct {
	Start, End, Numerator, Denominator int
	Cues                               []Cue
}

type asset struct {
	names, imports    []string
	exports           []byte
	count, headerSize int
	data              []byte
}

func nameAt(names []string, i int) (string, error) {
	if i < 0 || i >= len(names) {
		return "", fmt.Errorf("неверный индекс имени Unreal %d", i)
	}
	return names[i], nil
}
func openAsset(h, d []byte) (asset, error) {
	a := asset{headerSize: len(h), data: d}
	if len(h) < 77 || le.Uint32(h) != 0x9e2a83c1 {
		return a, fmt.Errorf("нужна пара .uasset/.uexp в формате UE4")
	}
	at := func(pos int) int { return int(int32(le.Uint32(h[pos:]))) }
	nn, no, ne, eo, ni, io, end := at(41), at(45), at(57), at(61), at(65), at(69), at(73)
	if no < 77 || io < no || eo < io || end < eo || end > len(h) || nn < 0 || nn > (io-no)/8 || ni < 0 || eo-io != ni*28 || ne <= 0 || end-eo != ne*104 {
		return a, fmt.Errorf("неподдерживаемая таблица объектов .uasset")
	}
	r := reader{b: h[no:io]}
	for range nn {
		a.names = append(a.names, r.str())
		r.take(4)
	}
	if r.err != nil {
		return a, r.err
	}
	for i := io; i < eo; i += 28 {
		n, e := nameAt(a.names, at(i+20))
		if e != nil {
			return a, e
		}
		a.imports = append(a.imports, n)
	}
	a.exports = h[eo:end]
	a.count = ne
	return a, nil
}
func (a asset) tags(data []byte) (map[string][]byte, error) {
	r := reader{b: data}
	tags := map[string][]byte{}
	for r.err == nil {
		k, e := nameAt(a.names, r.i32())
		if e != nil {
			return nil, e
		}
		r.take(4)
		if k == "None" {
			return tags, r.err
		}
		typ, e := nameAt(a.names, r.i32())
		if e != nil {
			return nil, e
		}
		r.take(4)
		n := r.i32()
		r.take(4)
		switch typ {
		case "StructProperty":
			r.take(24)
		case "EnumProperty", "ByteProperty", "ArrayProperty", "SetProperty":
			r.take(8)
		case "MapProperty":
			r.take(16)
		case "BoolProperty":
			r.take(1)
		}
		if guid := r.take(1); len(guid) > 0 && guid[0] != 0 {
			r.take(16)
		}
		tags[k] = r.take(n)
	}
	return nil, r.err
}
func intProperty(v []byte, def int) int {
	if len(v) != 4 {
		return def
	}
	return int(int32(le.Uint32(v)))
}
func frameRange(v []byte) (int, int, error) {
	if len(v) != 10 || v[0] > 1 || v[5] > 1 {
		return 0, 0, fmt.Errorf("ожидался ограниченный диапазон кадров")
	}
	// В сериализованном TRange 0 означает исключённую, 1 — включённую границу.
	lo, hi := intProperty(v[1:5], 0), intProperty(v[6:], 0)
	if v[0] == 0 {
		lo++
	}
	if v[5] == 1 {
		hi++
	}
	return lo, hi, nil
}

// ReadSequence читает время сцены и секции указанного класса со ссылкой на объект реплики.
func ReadSequence(header, data []byte, section, property string) (Sequence, error) {
	var seq Sequence
	a, err := openAsset(header, data)
	if err != nil {
		return seq, err
	}
	for i := 0; i < a.count; i++ {
		e := a.exports[i*104:]
		class := intProperty(e[:4], 0)
		if class >= 0 {
			continue
		}
		cls, err := nameAt(a.imports, -class-1)
		if err != nil {
			return seq, err
		}
		if cls != "MovieScene" && cls != section {
			continue
		}
		size, off := le.Uint64(e[28:]), le.Uint64(e[36:])
		if off < uint64(a.headerSize) {
			return seq, fmt.Errorf("неверное начало объекта")
		}
		pos := off - uint64(a.headerSize)
		if pos > uint64(len(data)) || size > uint64(len(data))-pos {
			return seq, fmt.Errorf("неполный экспорт объекта %s", cls)
		}
		tags, err := a.tags(data[pos : pos+size])
		if err != nil {
			return seq, err
		}
		if cls == "MovieScene" {
			seq.Start, seq.End, err = frameRange(tags["PlaybackRange"])
			if err != nil {
				return seq, err
			}
			rate, err := a.tags(tags["TickResolution"])
			if err != nil {
				return seq, err
			}
			seq.Numerator = intProperty(rate["Numerator"], 0)
			seq.Denominator = intProperty(rate["Denominator"], 1)
			continue
		}
		if tags[property] == nil {
			continue
		}
		n := intProperty(tags[property], 0)
		ref, err := nameAt(a.imports, -n-1)
		if err != nil {
			return seq, err
		}
		lo, hi, err := frameRange(tags["SectionRange"])
		if err != nil {
			return seq, err
		}
		seq.Cues = append(seq.Cues, Cue{ref, lo, hi})
	}
	if seq.Numerator <= 0 || seq.Denominator <= 0 {
		return seq, fmt.Errorf("не удалось определить частоту времени Sequencer")
	}
	return seq, nil
}

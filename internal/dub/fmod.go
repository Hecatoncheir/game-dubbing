package dub

import (
	"bytes"
	"fmt"
	"strings"
)

type location struct{ start, size int }
type bankLayout struct{ snd, table location }

// В профиле Dispatch используется один FSB5 внутри последнего блока SND банка FEV.
func locateBank(b []byte) (bankLayout, error) {
	var layout bankLayout
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "FEV " || uint64(le.Uint32(b[4:]))+8 != uint64(len(b)) {
		return layout, fmt.Errorf("ожидался RIFF FEV")
	}
	var walk func(int, int, int) error
	walk = func(pos, end, depth int) error {
		if depth > 16 {
			return fmt.Errorf("слишком много уровней LIST")
		}
		for pos < end {
			if end-pos < 8 {
				return fmt.Errorf("неполный заголовок RIFF")
			}
			size := int(le.Uint32(b[pos+4:]))
			start := pos + 8
			next := start + size
			if next > end {
				return fmt.Errorf("повреждена длина блока RIFF")
			}
			switch string(b[pos : pos+4]) {
			case "LIST":
				if size < 4 {
					return fmt.Errorf("пустой LIST")
				}
				if err := walk(start+4, next, depth+1); err != nil {
					return err
				}
			case "SNDH":
				if size != 12 || layout.table.size != 0 {
					return fmt.Errorf("нужен банк с одним FSB5")
				}
				layout.table = location{start, size}
			case "SND ":
				if depth != 0 || next != len(b) || layout.snd.size != 0 {
					return fmt.Errorf("неподдерживаемая структура SND")
				}
				layout.snd = location{start, size}
			}
			pos = next + (size % 2)
		}
		return nil
	}
	if err := walk(12, len(b), 0); err != nil {
		return layout, err
	}
	if layout.snd.size == 0 || layout.table.size == 0 {
		return layout, fmt.Errorf("отсутствует SND или SNDH")
	}
	return layout, nil
}

type fsbExtra struct {
	kind uint32
	data []byte
}
type fsbSample struct {
	name   string
	mode   uint64
	offset int
	extras []fsbExtra
}
type fsbBank struct {
	header, names, data []byte
	samples             []fsbSample
}

func parseFSB(raw []byte) (fsbBank, error) {
	var f fsbBank
	if len(raw) < 60 || string(raw[:4]) != "FSB5" || le.Uint32(raw[4:]) != 1 || le.Uint32(raw[24:]) != 15 {
		return f, fmt.Errorf("нужен FSB5 v1 Vorbis")
	}
	n := int(le.Uint32(raw[8:]))
	h := int(le.Uint32(raw[12:]))
	names := int(le.Uint32(raw[16:]))
	d := int(le.Uint32(raw[20:]))
	if n == 0 || n > h/8 || n > names/4 || 60+h+names+d != len(raw) {
		return f, fmt.Errorf("повреждены размеры FSB5")
	}
	f.header = raw[:60]
	f.names = raw[60+h : 60+h+names]
	f.data = raw[60+h+names:]
	headers := raw[60 : 60+h]
	for i := 0; i < n; i++ {
		off := int(le.Uint32(f.names[i*4:]))
		if off < 4*n || off >= names || len(headers) < 8 {
			return f, fmt.Errorf("неверная таблица записей FSB5")
		}
		name, _, ok := bytes.Cut(f.names[off:], []byte{0})
		if !ok {
			return f, fmt.Errorf("неполное имя FSB5")
		}
		mode := le.Uint64(headers)
		headers = headers[8:]
		s := fsbSample{name: string(name), mode: mode, offset: int(mode>>7&0x7ffffff) * 32}
		if s.offset >= len(f.data) || (i == 0 && s.offset != 0) || (i > 0 && s.offset <= f.samples[i-1].offset) {
			return f, fmt.Errorf("неверное смещение %s", s.name)
		}
		more := mode&1 != 0
		for more {
			if len(headers) < 4 {
				return f, fmt.Errorf("неполный заголовок %s", s.name)
			}
			word := le.Uint32(headers)
			headers = headers[4:]
			size := int(word >> 1 & 0xffffff)
			if size > len(headers) {
				return f, fmt.Errorf("неполный блок %s", s.name)
			}
			s.extras = append(s.extras, fsbExtra{word >> 25, headers[:size]})
			headers = headers[size:]
			more = word&1 != 0
		}
		f.samples = append(f.samples, s)
	}
	return f, nil
}

func (s *fsbSample) replace(v encodedVoice) error {
	rates := []int{4000, 8000, 11000, 11025, 16000, 22050, 24000, 32000, 44100, 48000, 96000}
	freq := int(s.mode >> 1 & 15)
	rate := 0
	if freq < len(rates) {
		rate = rates[freq]
	}
	channels := []int{1, 2, 6, 8}[s.mode>>5&3]
	var setup *fsbExtra
	for i := range s.extras {
		e := &s.extras[i]
		switch e.kind {
		case 1:
			if len(e.data) < 1 {
				return fmt.Errorf("неверный параметр каналов")
			}
			channels = int(e.data[0])
		case 2:
			if len(e.data) < 4 {
				return fmt.Errorf("неверная частота")
			}
			rate = int(le.Uint32(e.data))
		case 11:
			setup = e
		}
	}
	if rate != v.rate || channels != v.channels || s.mode>>34 != v.frames {
		return fmt.Errorf("%s: число отсчётов, частота или каналы отличаются от оригинала", s.name)
	}
	if setup == nil || len(setup.data) < 8 || !bytes.Equal(setup.data[:4], v.metadata[:4]) {
		return fmt.Errorf("%s: таблица Vorbis не совпала, проверьте vorbis_quality", s.name)
	}
	setup.data = v.metadata
	return nil
}

func align32(data []byte) []byte { return append(data, make([]byte, (-len(data))&31)...) }
func (f fsbBank) rebuild(voices map[string]encodedVoice) ([]byte, error) {
	var headers, audio []byte
	seen := map[string]bool{}
	for i, s := range f.samples {
		end := len(f.data)
		if i+1 < len(f.samples) {
			end = f.samples[i+1].offset
		}
		segment := f.data[s.offset:end]
		if v, ok := voices[s.name]; ok {
			if seen[s.name] {
				return nil, fmt.Errorf("неоднозначное имя %s", s.name)
			}
			seen[s.name] = true
			if err := s.replace(v); err != nil {
				return nil, err
			}
			segment = v.payload
		}
		if uint64(len(audio)) > 0xffffffe0 {
			return nil, fmt.Errorf("превышен размер FSB5")
		}
		s.mode = (s.mode &^ (uint64(0x7ffffff) << 7)) | uint64(len(audio)/32)<<7
		headers = le.AppendUint64(headers, s.mode)
		for j, e := range s.extras {
			word := e.kind<<25 | uint32(len(e.data))<<1
			if j+1 < len(s.extras) {
				word |= 1
			}
			headers = le.AppendUint32(headers, word)
			headers = append(headers, e.data...)
		}
		audio = align32(append(audio, segment...))
	}
	for id := range voices {
		if !seen[id] {
			return nil, fmt.Errorf("в банке не найден звук %s", id)
		}
	}
	out := append([]byte(nil), f.header...)
	out = append(out, headers...)
	out = align32(append(out, f.names...))
	le.PutUint32(out[12:], uint32(len(headers)))
	le.PutUint32(out[16:], uint32(len(out)-60-len(headers)))
	le.PutUint32(out[20:], uint32(len(audio)))
	return append(out, audio...), nil
}

func replaceBank(src []byte, voices map[string]encodedVoice) ([]byte, error) {
	layout, err := locateBank(src)
	if err != nil {
		return nil, err
	}
	table := layout.table.start
	off := int(le.Uint32(src[table+4:]))
	sz := int(le.Uint32(src[table+8:]))
	if off < layout.snd.start || off+sz != len(src) || sz < 60 || strings.Trim(string(src[layout.snd.start:off]), "\x00") != "" {
		return nil, fmt.Errorf("некорректная ссылка SNDH")
	}
	f, err := parseFSB(src[off:])
	if err != nil {
		return nil, err
	}
	fsb, err := f.rebuild(voices)
	if err != nil {
		return nil, err
	}
	result := append([]byte(nil), src[:off]...)
	result = append(result, fsb...)
	le.PutUint32(result[4:], uint32(len(result)-8))
	le.PutUint32(result[table+8:], uint32(len(fsb)))
	le.PutUint32(result[layout.snd.start-4:], uint32(len(result)-layout.snd.start))
	return result, nil
}

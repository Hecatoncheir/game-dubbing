package dub

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os/exec"
	"strconv"

	"game-dubbing/internal/activity"
)

var le = binary.LittleEndian

type encodedVoice struct {
	payload        []byte
	metadata       []byte
	frames         uint64
	channels, rate int
}

// Таблица поиска FSB содержит пары «номер отсчёта, смещение пакета».
func encodeVorbis(ctx context.Context, wav string, quality, channels int) (encodedVoice, error) {
	ogg, err := oggVorbis(ctx, wav, quality, channels)
	if err != nil {
		return encodedVoice{}, err
	}
	return readOgg(ogg)
}

func oggVorbis(ctx context.Context, wav string, quality, channels int) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", wav, "-map", "0:a:0", "-ac", strconv.Itoa(channels), "-c:a", "libvorbis", "-q:a", strconv.Itoa(quality), "-f", "ogg", "pipe:1")
	cmd.Stderr = activity.Stderr(ctx)
	return cmd.Output()
}

func readOgg(data []byte) (encodedVoice, error) {
	return parseOgg(data, nil)
}

func parseOgg(data []byte, header func([]byte) error) (encodedVoice, error) {
	var v encodedVoice
	var packet, seek []byte
	count := 0
	invalid := fmt.Errorf("повреждён поток Ogg Vorbis")
	for len(data) > 0 {
		if len(data) < 27 || string(data[:4]) != "OggS" {
			return v, invalid
		}
		n := int(data[26])
		if len(data) < 27+n {
			return v, invalid
		}
		granule := le.Uint64(data[6:14])
		eos := data[5]&4 != 0
		lacing := data[27 : 27+n]
		data = data[27+n:]
		for _, l := range lacing {
			if len(data) < int(l) {
				return v, invalid
			}
			packet = append(packet, data[:l]...)
			data = data[l:]
			if l == 255 {
				continue
			}
			if count < 3 && header != nil {
				if err := header(packet); err != nil {
					return v, err
				}
			}
			switch count {
			case 0:
				if len(packet) < 30 || !bytes.Equal(packet[:7], []byte("\x01vorbis")) {
					return v, invalid
				}
				v.channels = int(packet[11])
				v.rate = int(le.Uint32(packet[12:]))
			case 1:
				if !bytes.HasPrefix(packet, []byte("\x03vorbis")) {
					return v, invalid
				}
			case 2:
				if !bytes.HasPrefix(packet, []byte("\x05vorbis")) {
					return v, invalid
				}
				v.metadata = le.AppendUint32(nil, crc32.ChecksumIEEE(packet))
			default:
				if len(packet) == 0 || len(packet) >= 65535 {
					return v, invalid
				}
				v.payload = le.AppendUint16(v.payload, uint16(len(packet)))
				v.payload = append(v.payload, packet...)
			}
			count++
			packet = packet[:0]
		}
		if count > 3 && granule > 0 && granule < 1<<30 && !eos && len(packet) == 0 {
			seek = le.AppendUint32(seek, uint32(granule))
			seek = le.AppendUint32(seek, uint32(len(v.payload)))
		}
		if eos {
			v.frames = granule
		}
	}
	if count < 4 || v.frames == 0 || v.frames >= 1<<30 || len(packet) != 0 {
		return v, invalid
	}
	v.metadata = le.AppendUint32(v.metadata, uint32(len(seek)))
	v.metadata = append(v.metadata, seek...)
	v.payload = append(v.payload, 0, 0)
	return v, nil
}

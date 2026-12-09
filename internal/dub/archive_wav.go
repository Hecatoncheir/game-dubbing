package dub

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

var errInvalidWAV = errors.New("повреждённый WAV")
var errDecodeWAV = errors.New("требуется проверка декодером")

// Для PCM достаточно проверить контейнер и целое число звуковых кадров.
// Читаем только заголовки, независимо от размера дорожки.
func inspectArchiveWAV(ctx context.Context, r io.ReaderAt, size int64) error {
	var header [12]byte
	if size < int64(len(header)) {
		return errInvalidWAV
	}
	if _, err := r.ReadAt(header[:], 0); err != nil {
		return err
	}
	var order binary.ByteOrder = binary.LittleEndian
	switch string(header[:4]) {
	case "RIFF":
	case "RIFX":
		order = binary.BigEndian
	case "RF64", "BW64", "riff":
		// 64-битные варианты WAV отличаются расположением и размерами блоков.
		return errDecodeWAV
	default:
		return errInvalidWAV
	}
	end := int64(order.Uint32(header[4:])) + 8
	if string(header[8:]) != "WAVE" || end != size {
		return fmt.Errorf("%w: неверная длина или тип RIFF", errInvalidWAV)
	}
	var frameBytes, dataBytes int64
	var encoded bool
	for pos := int64(12); pos < end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if end-pos < 8 {
			return errInvalidWAV
		}
		if _, err := r.ReadAt(header[:8], pos); err != nil {
			return err
		}
		pos += 8
		n := int64(order.Uint32(header[4:8]))
		if n > end-pos {
			return fmt.Errorf("%w: неполный блок %.4s", errInvalidWAV, header[:4])
		}
		switch string(header[:4]) {
		case "fmt ":
			if frameBytes != 0 {
				return fmt.Errorf("%w: повторный блок формата", errInvalidWAV)
			}
			var err error
			frameBytes, encoded, err = archiveWAVFormat(r, pos, n, order)
			if err != nil {
				return err
			}
		case "data":
			if frameBytes == 0 || n == 0 || (!encoded && n%frameBytes != 0) {
				return fmt.Errorf("%w: неверная длина звуковых данных", errInvalidWAV)
			}
			dataBytes += n
		}
		pos += n + n%2
	}
	if dataBytes == 0 {
		return fmt.Errorf("%w: нет звуковых данных", errInvalidWAV)
	}
	if encoded {
		return errDecodeWAV
	}
	return nil
}

func archiveWAVFormat(r io.ReaderAt, pos, size int64, order binary.ByteOrder) (int64, bool, error) {
	var fmtBlock [40]byte
	if size < 16 || size == 17 {
		return 0, false, errInvalidWAV
	}
	if _, err := r.ReadAt(fmtBlock[:min(size, 40)], pos); err != nil {
		return 0, false, err
	}
	if size >= 18 && int64(order.Uint16(fmtBlock[16:])) > size-18 {
		return 0, false, errInvalidWAV
	}
	tag, channels := order.Uint16(fmtBlock[:]), uint64(order.Uint16(fmtBlock[2:]))
	rate, align, bits := uint64(order.Uint32(fmtBlock[4:])), uint64(order.Uint16(fmtBlock[12:])), uint64(order.Uint16(fmtBlock[14:]))
	if tag == 0 || channels == 0 || rate == 0 || align == 0 {
		return 0, false, errInvalidWAV
	}
	if tag == 0xfffe {
		if size < 40 || order.Uint16(fmtBlock[16:]) < 22 {
			return 0, false, errInvalidWAV
		}
		// GUID KSDATAFORMAT_SUBTYPE_PCM или IEEE_FLOAT.
		if !bytes.Equal(fmtBlock[26:40], []byte("\x00\x00\x00\x00\x10\x00\x80\x00\x00\xaa\x00\x38\x9b\x71")) {
			return int64(align), true, nil
		}
		tag = order.Uint16(fmtBlock[24:])
		if (tag == 1 || tag == 3) && order.Uint16(fmtBlock[18:]) > uint16(bits) {
			return 0, false, errInvalidWAV
		}
	}
	encoded := tag != 1 && tag != 3
	if !encoded && (bits == 0 || align != channels*((bits+7)/8) || uint64(order.Uint32(fmtBlock[8:])) != rate*align || tag == 3 && bits != 32 && bits != 64) {
		return 0, false, fmt.Errorf("%w: неверный формат PCM", errInvalidWAV)
	}
	return int64(align), encoded, nil
}

// Сжатые и 64-битные контейнеры проверяет декодер при упаковке.
func validateArchiveWAV(ctx context.Context, r io.ReaderAt, size int64) error {
	if err := inspectArchiveWAV(ctx, r, size); err != errDecodeWAV {
		return err
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-abort_on", "empty_output", "-threads", "1", "-err_detect", "explode", "-format_whitelist", "wav,w64", "-i", "pipe:0", "-map", "0:a:0", "-f", "null", "-")
	cmd.Stdin = io.NewSectionReader(r, 0, size)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			return fmt.Errorf("%w: FFmpeg не смог декодировать дорожку", errInvalidWAV)
		}
		return fmt.Errorf("проверка WAV через FFmpeg: %w", err)
	}
	return nil
}

func validateArchiveWAVFile(ctx context.Context, f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return validateArchiveWAV(ctx, f, info.Size())
}

func archiveWAVCandidate(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	err = inspectArchiveWAV(context.Background(), f, info.Size())
	return err == nil || err == errDecodeWAV
}

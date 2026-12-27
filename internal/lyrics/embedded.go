package lyrics

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// readEmbeddedLyrics extracts embedded synchronized (SYLT / LRC) or unsynchronized
// lyrics from an audio file without invoking external subprocesses.
func readEmbeddedLyrics(path string) string {
	if strings.EqualFold(filepath.Ext(path), ".mp3") {
		if sylt := readID3v2SYLT(path); sylt != "" {
			return sylt
		}
	}
	if tags, _, _, err := tagger.ReadTagsFast(path); err == nil {
		if raw := strings.TrimSpace(tags.Lyrics); raw != "" {
			return raw
		}
	}
	return ""
}

// readID3v2SYLT parses ID3v2.3/2.4 SYLT (synchronized lyrics) frames from an MP3 file
// and formats them as standard [mm:ss.xx] LRC lines.
func readID3v2SYLT(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	var hdr [10]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return ""
	}
	if string(hdr[:3]) != "ID3" {
		return ""
	}
	verMajor := hdr[3]
	if verMajor != 3 && verMajor != 4 {
		return ""
	}
	flags := hdr[5]
	tagSize := int(hdr[6]&0x7f)<<21 | int(hdr[7]&0x7f)<<14 | int(hdr[8]&0x7f)<<7 | int(hdr[9]&0x7f)
	if tagSize <= 0 || tagSize > 16<<20 {
		return ""
	}
	buf := make([]byte, tagSize)
	if _, err := io.ReadFull(f, buf); err != nil {
		return ""
	}
	pos := 0
	if flags&0x40 != 0 && len(buf) >= 4 {
		extSize := int(binary.BigEndian.Uint32(buf[:4]))
		if verMajor == 4 {
			extSize = int(buf[0]&0x7f)<<21 | int(buf[1]&0x7f)<<14 | int(buf[2]&0x7f)<<7 | int(buf[3]&0x7f)
		}
		if extSize > 0 && extSize < len(buf) {
			pos = extSize
		}
	}
	for pos+10 <= len(buf) {
		frameID := string(buf[pos : pos+4])
		if frameID == "\x00\x00\x00\x00" {
			break
		}
		var frameSize int
		if verMajor == 4 {
			frameSize = int(buf[pos+4]&0x7f)<<21 | int(buf[pos+5]&0x7f)<<14 | int(buf[pos+6]&0x7f)<<7 | int(buf[pos+7]&0x7f)
		} else {
			frameSize = int(binary.BigEndian.Uint32(buf[pos+4 : pos+8]))
		}
		pos += 10
		if frameSize <= 0 || pos+frameSize > len(buf) {
			break
		}
		if frameID == "SYLT" {
			if lrc := parseSYLTFrame(buf[pos : pos+frameSize]); lrc != "" {
				return lrc
			}
		}
		pos += frameSize
	}
	return ""
}

func parseSYLTFrame(data []byte) string {
	// SYLT layout: encoding(1) + language(3) + timestamp_format(1) + content_type(1) + descriptor(NUL-terminated) + entries
	if len(data) < 7 {
		return ""
	}
	enc := data[0]
	tsFormat := data[4]
	if tsFormat != 2 {
		// Only millisecond timestamps (format 2) map cleanly to LRC.
		return ""
	}
	cur := 6
	bigEndian := enc == 2
	_, next, bigEndian := readEncodedStringUntilNull(data[cur:], enc, bigEndian)
	cur += next
	if cur >= len(data) {
		return ""
	}
	var lines []string
	for cur < len(data) {
		var text string
		var consumed int
		text, consumed, bigEndian = readEncodedStringUntilNull(data[cur:], enc, bigEndian)
		if consumed == 0 {
			break
		}
		cur += consumed
		if cur+4 > len(data) {
			break
		}
		ms := binary.BigEndian.Uint32(data[cur : cur+4])
		cur += 4
		clean := strings.TrimSpace(strings.ReplaceAll(text, "\r", ""))
		if clean == "" {
			continue
		}
		mins := ms / 60000
		secs := (ms % 60000) / 1000
		cs := (ms % 1000) / 10
		lines = append(lines, fmt.Sprintf("[%02d:%02d.%02d]%s", mins, secs, cs, clean))
	}
	return strings.Join(lines, "\n")
}

func readEncodedStringUntilNull(b []byte, enc byte, bigEndian bool) (string, int, bool) {
	if enc == 1 || enc == 2 {
		// UTF-16 (with or without BOM), double-NUL terminated
		for i := 0; i+1 < len(b); i += 2 {
			if b[i] == 0 && b[i+1] == 0 {
				decoded, nextBE := decodeUTF16Bytes(b[:i], bigEndian)
				return decoded, i + 2, nextBE
			}
		}
		return "", 0, bigEndian
	}
	idx := bytes.IndexByte(b, 0)
	if idx < 0 {
		return "", 0, bigEndian
	}
	if enc == 0 {
		// ISO-8859-1 (Latin-1): each byte maps directly to its Unicode code point.
		runes := make([]rune, idx)
		for i, c := range b[:idx] {
			runes[i] = rune(c)
		}
		return string(runes), idx + 1, bigEndian
	}
	return string(b[:idx]), idx + 1, bigEndian
}

func decodeUTF16Bytes(b []byte, bigEndian bool) (string, bool) {
	if len(b) < 2 {
		return "", bigEndian
	}
	if b[0] == 0xFE && b[1] == 0xFF {
		bigEndian = true
		b = b[2:]
	} else if b[0] == 0xFF && b[1] == 0xFE {
		bigEndian = false
		b = b[2:]
	}
	u16 := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u16 = append(u16, binary.BigEndian.Uint16(b[i:i+2]))
		} else {
			u16 = append(u16, binary.LittleEndian.Uint16(b[i:i+2]))
		}
	}
	return string(utf16.Decode(u16)), bigEndian
}

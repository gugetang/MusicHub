package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

var audioExts = map[string]bool{".mp3": true, ".flac": true, ".m4a": true, ".ogg": true, ".wav": true, ".aac": true, ".opus": true}

func scanMusicDir(store *Store, dir string) (int, error) {
	count := 0
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if !audioExts[ext] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		sg := &Song{Path: path, Size: info.Size(), Format: strings.TrimPrefix(ext, ".")}
		sg.Title = strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
		sg.Artist = "未知歌手"
		sg.Album = "未知专辑"
		var cover []byte
		var coverMime string
		if data, err := os.ReadFile(path); err == nil {
			// 只读头部解析标签，避免大文件全读；封面可能较大，限 8MB 头部
			head := data
			if len(head) > 8<<20 {
				head = head[:8<<20]
			}
			switch ext {
			case ".mp3":
				parseID3v2(head, sg, &cover, &coverMime)
			case ".flac":
				parseFLAC(head, sg, &cover, &coverMime)
			}
		}
		if err := store.upsertSong(sg, cover, coverMime); err == nil {
			count++
		}
		return nil
	})
	return count, err
}

// ---- ID3v2 ----
func parseID3v2(data []byte, sg *Song, cover *[]byte, coverMime *string) {
	if len(data) < 10 || string(data[:3]) != "ID3" {
		return
	}
	ver := data[3]
	size := int(data[6]&0x7f)<<21 | int(data[7]&0x7f)<<14 | int(data[8]&0x7f)<<7 | int(data[9]&0x7f)
	end := 10 + size
	if end > len(data) {
		end = len(data)
	}
	pos := 10
	for pos+10 <= end {
		id := string(data[pos : pos+4])
		if id[0] == 0 {
			break
		}
		var fsize int
		if ver >= 4 {
			fsize = int(data[pos+4]&0x7f)<<21 | int(data[pos+5]&0x7f)<<14 | int(data[pos+6]&0x7f)<<7 | int(data[pos+7]&0x7f)
		} else {
			fsize = int(binary.BigEndian.Uint32(data[pos+4 : pos+8]))
		}
		if fsize <= 0 || pos+10+fsize > end {
			break
		}
		frame := data[pos+10 : pos+10+fsize]
		switch id {
		case "TIT2":
			if v := decodeID3Text(frame); v != "" {
				sg.Title = v
			}
		case "TPE1":
			if v := decodeID3Text(frame); v != "" {
				sg.Artist = v
			}
		case "TALB":
			if v := decodeID3Text(frame); v != "" {
				sg.Album = v
			}
		case "TLEN":
			if v := decodeID3Text(frame); v != "" {
				var ms int
				for _, c := range v {
					if c >= '0' && c <= '9' {
						ms = ms*10 + int(c-'0')
					}
				}
				sg.Duration = ms / 1000
			}
		case "APIC":
			if len(frame) > 1 {
				rest := frame[1:]
				// mime 以 0 结尾
				if i := bytes.IndexByte(rest, 0); i >= 0 {
					mime := string(rest[:i])
					rest = rest[i+1:]
					if len(rest) > 1 {
						rest = rest[1:] // picture type
						// description 以 0 结尾（UTF-16 时双 0，简化处理）
						if frame[0] == 1 || frame[0] == 2 {
							for j := 0; j+1 < len(rest); j += 2 {
								if rest[j] == 0 && rest[j+1] == 0 {
									rest = rest[j+2:]
									break
								}
							}
						} else if i := bytes.IndexByte(rest, 0); i >= 0 {
							rest = rest[i+1:]
						}
						if len(rest) > 0 {
							*cover = append([]byte(nil), rest...)
							*coverMime = mime
						}
					}
				}
			}
		}
		pos += 10 + fsize
	}
}

func decodeID3Text(frame []byte) string {
	if len(frame) < 1 {
		return ""
	}
	enc, body := frame[0], frame[1:]
	var s string
	switch enc {
	case 0: // ISO-8859-1
		runes := make([]rune, len(body))
		for i, b := range body {
			runes[i] = rune(b)
		}
		s = string(runes)
	case 1, 2: // UTF-16
		if len(body) >= 2 && body[0] == 0xFF && body[1] == 0xFE {
			body = body[2:]
			u := make([]uint16, len(body)/2)
			for i := range u {
				u[i] = binary.LittleEndian.Uint16(body[i*2:])
			}
			s = string(utf16.Decode(u))
		} else {
			if len(body) >= 2 && body[0] == 0xFE && body[1] == 0xFF {
				body = body[2:]
			}
			u := make([]uint16, len(body)/2)
			for i := range u {
				u[i] = binary.BigEndian.Uint16(body[i*2:])
			}
			s = string(utf16.Decode(u))
		}
	default: // UTF-8
		s = string(body)
	}
	return strings.TrimRight(s, "\x00 ")
}

// ---- FLAC Vorbis comment + picture ----
func parseFLAC(data []byte, sg *Song, cover *[]byte, coverMime *string) {
	if len(data) < 4 || string(data[:4]) != "fLaC" {
		return
	}
	pos := 4
	for pos+4 <= len(data) {
		last := data[pos]&0x80 != 0
		btype := data[pos] & 0x7f
		blen := int(data[pos+1])<<16 | int(data[pos+2])<<8 | int(data[pos+3])
		pos += 4
		if pos+blen > len(data) {
			return
		}
		block := data[pos : pos+blen]
		switch btype {
		case 0: // STREAMINFO: 采样率/总采样数算时长
			if len(block) >= 18 {
				sampleRate := int(block[10])<<12 | int(block[11])<<4 | int(block[12])>>4
				total := int64(block[13]&0x0f)<<32 | int64(binary.BigEndian.Uint32(block[14:18]))
				if sampleRate > 0 && total > 0 {
					sg.Duration = int(total / int64(sampleRate))
				}
			}
		case 4: // Vorbis comment
			parseVorbisComment(block, sg)
		case 6: // Picture
			if len(block) > 8 {
				p := 4
				mimeLen := int(binary.BigEndian.Uint32(block[p:]))
				p += 4
				if p+mimeLen <= len(block) {
					mime := string(block[p : p+mimeLen])
					p += mimeLen
					if p+4 <= len(block) {
						descLen := int(binary.BigEndian.Uint32(block[p:]))
						p += 4 + descLen + 16
						if p+4 <= len(block) {
							dataLen := int(binary.BigEndian.Uint32(block[p:]))
							p += 4
							if p+dataLen <= len(block) && dataLen > 0 {
								*cover = append([]byte(nil), block[p:p+dataLen]...)
								*coverMime = mime
							}
						}
					}
				}
			}
		}
		pos += blen
		if last {
			return
		}
	}
}

func parseVorbisComment(block []byte, sg *Song) {
	if len(block) < 4 {
		return
	}
	p := 0
	vendorLen := int(binary.LittleEndian.Uint32(block[p:]))
	p += 4 + vendorLen
	if p+4 > len(block) {
		return
	}
	n := int(binary.LittleEndian.Uint32(block[p:]))
	p += 4
	for i := 0; i < n && p+4 <= len(block); i++ {
		l := int(binary.LittleEndian.Uint32(block[p:]))
		p += 4
		if p+l > len(block) {
			return
		}
		kv := string(block[p : p+l])
		p += l
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(k) {
		case "TITLE":
			sg.Title = v
		case "ARTIST":
			sg.Artist = v
		case "ALBUM":
			sg.Album = v
		}
	}
}

func contentTypeFor(ext string) string {
	switch strings.ToLower(ext) {
	case ".mp3":
		return "audio/mpeg"
	case ".flac":
		return "audio/flac"
	case ".m4a", ".aac":
		return "audio/mp4"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".wav":
		return "audio/wav"
	}
	return "application/octet-stream"
}

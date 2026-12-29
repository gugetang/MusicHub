package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

var audioExts = map[string]bool{".mp3": true, ".flac": true, ".m4a": true, ".ogg": true, ".wav": true, ".aac": true, ".opus": true}

const maxTagHeadBytes = 8 << 20 // 标签/封面只读文件头 8MB，不全读大文件

// pathWithin 判断 p 是否在 root 内（含 root 本身）；两者都应为已清理的绝对路径
func pathWithin(root, p string) bool {
	if p == root {
		return true
	}
	return strings.HasPrefix(p, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// resolveWithinDir 解析符号链接后校验目标仍在 dir 内，返回解析后的绝对路径
func resolveWithinDir(dir, path string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	if !pathWithin(root, resolved) {
		return "", fmt.Errorf("文件不在音乐目录内")
	}
	return resolved, nil
}

// localSongFilePath 播放前校验：索引路径解析后必须仍在当前 music_dir 内
// （防符号链接指向目录外、防 music_dir 变更后旧索引越界播放）
func (a *App) localSongFilePath(sg *Song) (string, error) {
	dir := a.musicDir()
	if dir == "" {
		return "", fmt.Errorf("未设置音乐目录")
	}
	return resolveWithinDir(dir, sg.Path)
}

func scanMusicDir(store *Store, dir string) (int, error) {
	store.scanMu.Lock()
	defer store.scanMu.Unlock()
	if dir == "" {
		return 0, fmt.Errorf("未设置音乐目录")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return 0, err // 目录不存在：直接报错，绝不清理索引
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("音乐目录不是文件夹: %s", dir)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return 0, err
	}
	if root, err = filepath.Abs(root); err != nil {
		return 0, err
	}
	indexed, err := store.songIndexState()
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	count := 0
	walkErr := false
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			walkErr = true // 子目录读不了等：跳过该处，且本次不做 stale 清理
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if !audioExts[ext] {
			return nil
		}
		// 符号链接目标必须在音乐目录内；普通文件由遍历保证在内
		resolved := path
		if d.Type()&os.ModeSymlink != 0 {
			r, err := resolveWithinDir(root, path)
			if err != nil {
				return nil
			}
			resolved = r
		}
		fi, err := os.Stat(resolved)
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		seen[resolved] = true
		count++
		mtimeNs := fi.ModTime().UnixNano()
		// 增量：size+mtime 未变则跳过读头解析与写库
		if prev, ok := indexed[resolved]; ok && prev[0] == fi.Size() && prev[1] == mtimeNs && mtimeNs != 0 {
			return nil
		}
		sg := &Song{Path: resolved, Size: fi.Size(), Format: strings.TrimPrefix(ext, ".")}
		sg.Title = strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
		sg.Artist = "未知歌手"
		sg.Album = "未知专辑"
		var cover []byte
		var coverMime string
		if ext == ".mp3" || ext == ".flac" {
			if f, err := os.Open(resolved); err == nil {
				head, _ := io.ReadAll(io.LimitReader(f, maxTagHeadBytes))
				_ = f.Close()
				if ext == ".mp3" {
					parseID3v2(head, sg, &cover, &coverMime)
				} else {
					parseFLAC(head, sg, &cover, &coverMime)
				}
			}
		}
		_ = store.upsertSong(sg, cover, coverMime, mtimeNs)
		return nil
	})
	if err != nil {
		return count, err
	}
	// stale 清理：仅在遍历完整成功时。删除本次未见且（在扫描目录内，或文件已不存在）的索引；
	// 目录外且文件仍存在的旧索引保留（换目录不误删，播放时另有目录校验）。
	if !walkErr {
		var stale []string
		for p := range indexed {
			if seen[p] {
				continue
			}
			if pathWithin(root, p) {
				stale = append(stale, p)
				continue
			}
			// 旧版相对路径等：能解析到扫描目录内也算本目录 stale
			if abs, err := filepath.Abs(p); err == nil && pathWithin(root, abs) {
				stale = append(stale, p)
				continue
			}
			if _, err := os.Stat(p); os.IsNotExist(err) {
				stale = append(stale, p)
			}
		}
		if err := store.deleteSongsByPaths(stale); err != nil {
			return count, err
		}
	}
	return count, nil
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

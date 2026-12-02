package download

import (
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const maxBencodeDepth = 64

// TorrentInfo 种子解析信息（仅保留 BitTorrent v1 info hash，同时兼容 Hybrid 种子）
type TorrentInfo struct {
	Name      string // 种子名称（取自 info.name 或磁力链接 dn 参数）
	Hash      string // BitTorrent v1 info hash（40 位小写十六进制）
	MagnetURI string // 磁力链接
	File      []byte // 原始 .torrent 文件字节（磁力链接时为空）
}

func (t TorrentInfo) String() string {
	return fmt.Sprintf("Name: %s\n Hash: %s\n MagnetURI: %s",
		t.Name, t.Hash, t.MagnetURI)
}

// ParseTorrent 解析 .torrent 文件字节，提取 v1 info hash、名称与磁力链接。
// 兼容纯 v1 与 Hybrid（v1+v2）种子；不支持无 info.pieces 的纯 v2 种子。
func ParseTorrent(torrent []byte) (*TorrentInfo, error) {
	if len(torrent) == 0 || torrent[0] != 'd' {
		return nil, errors.New("无效的种子文件：根节点不是 bencode 字典")
	}

	var (
		infoRaw  []byte
		trackers []string
		seenTR   = make(map[string]struct{})
	)
	addTracker := func(tr string) {
		tr = strings.TrimSpace(tr)
		if tr == "" {
			return
		}
		if _, ok := seenTR[tr]; ok {
			return
		}
		seenTR[tr] = struct{}{}
		trackers = append(trackers, tr)
	}

	pos := 1
	for pos < len(torrent) && torrent[pos] != 'e' {
		key, next, err := readBencodeString(torrent, pos)
		if err != nil {
			return nil, fmt.Errorf("解析种子键失败: %w", err)
		}
		valStart := next
		valEnd, err := skipBencodeValue(torrent, valStart, 0)
		if err != nil {
			return nil, fmt.Errorf("解析种子字段 %q 失败: %w", key, err)
		}

		switch string(key) {
		case "info":
			infoRaw = torrent[valStart:valEnd]
		case "announce":
			if tr, _, err := readBencodeString(torrent, valStart); err == nil {
				addTracker(string(tr))
			}
		case "announce-list":
			for _, tr := range readAnnounceList(torrent[valStart:valEnd]) {
				addTracker(tr)
			}
		}
		pos = valEnd
	}
	if pos >= len(torrent) || torrent[pos] != 'e' {
		return nil, errors.New("无效的种子文件：顶层字典未正常结束")
	}
	if len(infoRaw) == 0 || infoRaw[0] != 'd' {
		return nil, errors.New("无效的种子文件：缺少 info 字典")
	}

	name, hasPieces, err := parseInfoDict(infoRaw)
	if err != nil {
		return nil, err
	}
	if !hasPieces {
		return nil, errors.New("不支持纯 v2 种子（缺少 v1 info.pieces）")
	}

	sum := sha1.Sum(infoRaw)
	hash := hex.EncodeToString(sum[:])

	return &TorrentInfo{
		Name:      name,
		Hash:      hash,
		MagnetURI: buildMagnetURI(hash, name, trackers),
		File:      torrent,
	}, nil
}

// ParseTorrentURL 解析磁力链接，提取 v1 info hash（支持 40 位 hex 与 32 位 base32）与名称。
func ParseTorrentURL(torrentURL string) (*TorrentInfo, error) {
	u, err := url.Parse(strings.TrimSpace(torrentURL))
	if err != nil {
		return nil, fmt.Errorf("解析磁力链接失败: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "magnet") {
		return nil, fmt.Errorf("无效的磁力链接协议: %q", u.Scheme)
	}

	query := u.Query()
	var hash string
	for _, xt := range query["xt"] {
		if len(xt) > len("urn:btih:") && strings.EqualFold(xt[:len("urn:btih:")], "urn:btih:") {
			decoded, err := decodeBTIH(xt[len("urn:btih:"):])
			if err != nil {
				return nil, err
			}
			hash = decoded
			break
		}
	}
	if hash == "" {
		return nil, errors.New("磁力链接缺少有效的 v1 btih hash")
	}

	return &TorrentInfo{
		Name:      query.Get("dn"),
		Hash:      hash,
		MagnetURI: torrentURL,
	}, nil
}

// decodeBTIH 将 magnet xt=urn:btih:<raw> 的值规范化为 40 位小写十六进制 hash。
func decodeBTIH(raw string) (string, error) {
	switch len(raw) {
	case 40:
		if _, err := hex.DecodeString(raw); err != nil {
			return "", fmt.Errorf("无效的 hex btih: %w", err)
		}
		return strings.ToLower(raw), nil
	case 32:
		b, err := base32.StdEncoding.DecodeString(strings.ToUpper(raw))
		if err != nil || len(b) != sha1.Size {
			return "", fmt.Errorf("无效的 base32 btih: %q", raw)
		}
		return hex.EncodeToString(b), nil
	default:
		return "", fmt.Errorf("无效的 btih 长度: %d", len(raw))
	}
}

func buildMagnetURI(hash, name string, trackers []string) string {
	var sb strings.Builder
	sb.WriteString("magnet:?xt=urn:btih:")
	sb.WriteString(hash)
	if name != "" {
		sb.WriteString("&dn=")
		sb.WriteString(url.QueryEscape(name))
	}
	for _, tr := range trackers {
		sb.WriteString("&tr=")
		sb.WriteString(url.QueryEscape(tr))
	}
	return sb.String()
}

// parseInfoDict 扫描 info 字典顶层键，提取名称并确认存在 v1 pieces 字段。
func parseInfoDict(info []byte) (name string, hasPieces bool, err error) {
	var nameUTF8 string
	pos := 1
	for pos < len(info) && info[pos] != 'e' {
		key, next, err := readBencodeString(info, pos)
		if err != nil {
			return "", false, fmt.Errorf("解析 info 键失败: %w", err)
		}
		valStart := next
		valEnd, err := skipBencodeValue(info, valStart, 0)
		if err != nil {
			return "", false, fmt.Errorf("解析 info 字段 %q 失败: %w", key, err)
		}

		switch string(key) {
		case "pieces":
			hasPieces = true
		case "name":
			if v, _, err := readBencodeString(info, valStart); err == nil {
				name = string(v)
			}
		case "name.utf-8":
			if v, _, err := readBencodeString(info, valStart); err == nil {
				nameUTF8 = string(v)
			}
		}
		pos = valEnd
	}
	if nameUTF8 != "" {
		name = nameUTF8
	}
	return name, hasPieces, nil
}

// readAnnounceList 提取 announce-list（嵌套列表）中的所有 tracker URL。
func readAnnounceList(raw []byte) []string {
	if len(raw) < 2 || raw[0] != 'l' {
		return nil
	}
	var trackers []string
	pos := 1
	for pos < len(raw) && raw[pos] != 'e' {
		if raw[pos] != 'l' {
			next, err := skipBencodeValue(raw, pos, 0)
			if err != nil {
				return trackers
			}
			pos = next
			continue
		}
		pos++
		for pos < len(raw) && raw[pos] != 'e' {
			tr, next, err := readBencodeString(raw, pos)
			if err != nil {
				nextVal, skipErr := skipBencodeValue(raw, pos, 0)
				if skipErr != nil {
					return trackers
				}
				pos = nextVal
				continue
			}
			trackers = append(trackers, string(tr))
			pos = next
		}
		if pos < len(raw) && raw[pos] == 'e' {
			pos++
		}
	}
	return trackers
}

func readBencodeString(data []byte, pos int) ([]byte, int, error) {
	if pos >= len(data) || data[pos] < '0' || data[pos] > '9' {
		return nil, 0, fmt.Errorf("位置 %d 处不是有效的 bencode 字符串", pos)
	}
	length := 0
	for pos < len(data) && data[pos] >= '0' && data[pos] <= '9' {
		digit := int(data[pos] - '0')
		if length > (len(data)-digit)/10 {
			return nil, 0, errors.New("bencode 字符串长度溢出")
		}
		length = length*10 + digit
		pos++
	}
	if pos >= len(data) || data[pos] != ':' {
		return nil, 0, errors.New("bencode 字符串缺少冒号")
	}
	pos++
	if length > len(data)-pos {
		return nil, 0, errors.New("bencode 字符串超出数据边界")
	}
	return data[pos : pos+length], pos + length, nil
}

func skipBencodeValue(data []byte, pos, depth int) (int, error) {
	if depth > maxBencodeDepth {
		return 0, errors.New("bencode 嵌套层级过深")
	}
	if pos >= len(data) {
		return 0, errors.New("bencode 数据意外结束")
	}

	switch data[pos] {
	case 'i':
		pos++
		if pos < len(data) && data[pos] == '-' {
			pos++
		}
		start := pos
		for pos < len(data) && data[pos] >= '0' && data[pos] <= '9' {
			pos++
		}
		if pos == start || pos >= len(data) || data[pos] != 'e' {
			return 0, errors.New("无效的 bencode 整数")
		}
		return pos + 1, nil

	case 'l':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			pos, err = skipBencodeValue(data, pos, depth+1)
			if err != nil {
				return 0, err
			}
		}
		if pos >= len(data) || data[pos] != 'e' {
			return 0, errors.New("bencode 列表未正常结束")
		}
		return pos + 1, nil

	case 'd':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			_, pos, err = readBencodeString(data, pos)
			if err != nil {
				return 0, err
			}
			pos, err = skipBencodeValue(data, pos, depth+1)
			if err != nil {
				return 0, err
			}
		}
		if pos >= len(data) || data[pos] != 'e' {
			return 0, errors.New("bencode 字典未正常结束")
		}
		return pos + 1, nil

	default:
		_, next, err := readBencodeString(data, pos)
		return next, err
	}
}

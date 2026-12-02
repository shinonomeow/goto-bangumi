package download

import (
	"encoding/base32"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseTorrent(t *testing.T) {
	tests := []struct {
		name     string
		filePath string
		wantName string
		wantHash string
		wantErr  bool
	}{
		{
			name:     "Hybrid torrent (V1 + V2)",
			filePath: "./test_data/test1.torrent",
			wantName: "[樱桃花字幕组] Rock wa Lady no Tashinami deshite - 02（1080P） [B7ADB92B].mp4",
			wantHash: "32587df888ce2b3f7d9df67854ea10e50153a55c",
			wantErr:  false,
		},
		{
			name:     "V1 only torrent",
			filePath: "./test_data/test2.torrent",
			wantName: "[Skymoon-Raws] SPY×FAMILY Season 3 - 41 [ViuTV][WEB-DL][CHT][SRT][1080p][AVC AAC].mkv",
			wantHash: "7a34f9ba65b362c424524057882357e191368f2e",
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			absPath, err := filepath.Abs(tt.filePath)
			if err != nil {
				t.Fatalf("Failed to get absolute path: %v", err)
			}

			data, err := os.ReadFile(absPath)
			if err != nil {
				t.Fatalf("Failed to read torrent file %s: %v", tt.filePath, err)
			}

			torrentInfo, err := ParseTorrent(data)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseTorrent() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if err == nil {
				if torrentInfo.Name != tt.wantName {
					t.Errorf("Name = %q, want %q", torrentInfo.Name, tt.wantName)
				}
				if torrentInfo.Hash != tt.wantHash {
					t.Errorf("Hash = %q, want %q", torrentInfo.Hash, tt.wantHash)
				}
				if !strings.HasPrefix(torrentInfo.MagnetURI, "magnet:?xt=urn:btih:"+tt.wantHash) {
					t.Errorf("MagnetURI = %q, want prefix %q", torrentInfo.MagnetURI, "magnet:?xt=urn:btih:"+tt.wantHash)
				}
				// 生成的 MagnetURI 应能被 ParseTorrentURL 反向解析出相同 Hash 与 Name
				roundTrip, err := ParseTorrentURL(torrentInfo.MagnetURI)
				if err != nil {
					t.Fatalf("ParseTorrentURL(MagnetURI) error = %v", err)
				}
				if roundTrip.Hash != tt.wantHash || roundTrip.Name != tt.wantName {
					t.Errorf("roundTrip = %+v, want Hash=%q Name=%q", roundTrip, tt.wantHash, tt.wantName)
				}

				t.Logf("✓ Torrent Info:\n%s", torrentInfo.String())
			}
		})
	}
}

func TestParseTorrent_InvalidInputs(t *testing.T) {
	tests := []struct {
		name        string
		data        []byte
		wantErrPart string
	}{
		{
			name:        "空数据",
			data:        nil,
			wantErrPart: "bencode 字典",
		},
		{
			name:        "非字典根节点",
			data:        []byte("li1ee"),
			wantErrPart: "bencode 字典",
		},
		{
			name:        "缺少 info 字段",
			data:        []byte("d8:announce15:http://t.co/anne"),
			wantErrPart: "缺少 info 字典",
		},
		{
			name:        "纯 v2 种子（无 pieces 字段）",
			data:        []byte("d4:infod12:meta versioni2e4:name4:testee"),
			wantErrPart: "纯 v2 种子",
		},
		{
			name:        "截断的 bencode",
			data:        []byte("d4:infod6:pieces20:short"),
			wantErrPart: "超出数据边界",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseTorrent(tt.data)
			if err == nil {
				t.Fatalf("ParseTorrent(%q) expected error, got nil", tt.name)
			}
			if !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.wantErrPart)
			}
		})
	}
}

func TestParseTorrentURL(t *testing.T) {
	wantHash := "32587df888ce2b3f7d9df67854ea10e50153a55c"
	rawBytes, _ := hex.DecodeString(wantHash)
	b32Hash := base32.StdEncoding.EncodeToString(rawBytes)

	tests := []struct {
		name     string
		uri      string
		wantHash string
		wantName string
		wantErr  bool
	}{
		{
			name:     "标准小写 hex 磁力",
			uri:      "magnet:?xt=urn:btih:" + wantHash + "&dn=Test+Anime+-+01",
			wantHash: wantHash,
			wantName: "Test Anime - 01",
		},
		{
			name:     "大写 hex 磁力",
			uri:      "magnet:?xt=urn:btih:" + strings.ToUpper(wantHash),
			wantHash: wantHash,
		},
		{
			name:     "Base32 编码磁力",
			uri:      "magnet:?xt=urn:btih:" + b32Hash + "&dn=Base32Anime",
			wantHash: wantHash,
			wantName: "Base32Anime",
		},
		{
			name:     "Hybrid 磁力（btmh 在前，btih 在后）",
			uri:      "magnet:?xt=urn:btmh:122017aec1ef77c038f5164ce6a8d4d40cd3674b325ec663ac5705a0c5d697a26b39&xt=urn:btih:" + wantHash,
			wantHash: wantHash,
		},
		{
			name:    "纯 v2 磁力（无 btih）",
			uri:     "magnet:?xt=urn:btmh:122017aec1ef77c038f5164ce6a8d4d40cd3674b325ec663ac5705a0c5d697a26b39",
			wantErr: true,
		},
		{
			name:    "缺少 xt 参数",
			uri:     "magnet:?dn=NoHash",
			wantErr: true,
		},
		{
			name:    "非法 hash 长度",
			uri:     "magnet:?xt=urn:btih:12345",
			wantErr: true,
		},
		{
			name:    "非 magnet 协议",
			uri:     "https://mikanani.me/Download/test.torrent",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := ParseTorrentURL(tt.uri)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseTorrentURL() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if info.Hash != tt.wantHash {
				t.Errorf("Hash = %q, want %q", info.Hash, tt.wantHash)
			}
			if info.Name != tt.wantName {
				t.Errorf("Name = %q, want %q", info.Name, tt.wantName)
			}
			if info.MagnetURI != tt.uri {
				t.Errorf("MagnetURI = %q, want %q", info.MagnetURI, tt.uri)
			}
		})
	}
}

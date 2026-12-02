package download

import (
	"bytes"
	"encoding/hex"
	"fmt"

	"github.com/anacrolix/torrent/metainfo"
)

// TorrentInfo 种子解析信息
type TorrentInfo struct {
	Name       string
	InfoHashV1 string
	InfoHashV2 string
	MagnetURI  string
	File       []byte
}

func (t TorrentInfo) String() string {
	return fmt.Sprintf("Name: %s\n InfoHashV1: %s\n InfoHashV2: %s\n MagnetURI: %s",
		t.Name, t.InfoHashV1, t.InfoHashV2, t.MagnetURI)
}

func ParseTorrent(torrent []byte) (*TorrentInfo, error) {
	// mikan_url := "https://mikanani.me/Download/20250515/32587df888ce2b3f7d9df67854ea10e50153a55c.torrent"
	//
	mi, err := metainfo.Load(bytes.NewReader(torrent))
	if err != nil {
		return nil, err
	}
	magnetV2, err := mi.MagnetV2()
	if err != nil {
		return nil, err
	}
	return parse(&magnetV2, torrent)
}

func ParseTorrentURL(torrentURL string) (*TorrentInfo, error) {
	magnetV2, err := metainfo.ParseMagnetV2Uri(torrentURL)
	if err != nil {
		return nil, err
	}
	return parse(&magnetV2, nil)
}

func parse(magnetV2 *metainfo.MagnetV2, torrent []byte) (*TorrentInfo, error) {
	v1Hash := ""
	if v1, ok := magnetV2.InfoHash.AsTuple(); ok {
		v1Hash = v1.HexString()
	}
	v2Hash := ""
	if v2, ok := magnetV2.V2InfoHash.AsTuple(); ok {
		v2Hash = hex.EncodeToString(v2[:])
	}
	ti := &TorrentInfo{
		Name:       magnetV2.DisplayName,
		InfoHashV1: v1Hash,
		InfoHashV2: v2Hash,
		MagnetURI:  magnetV2.String(),
		File:       torrent,
	}
	return ti, nil
}

package handlers

import (
	"context"
	"testing"

	"goto-bangumi/internal/conf"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/taskrunner"
)

func TestAddHandler_SetsDownloadUIDAndPersistsSending(t *testing.T) {
	const v1Hash = "32587df888ce2b3f7d9df67854ea10e50153a55c"
	magnet := "magnet:?xt=urn:btih:" + v1Hash

	tr := &model.Torrent{Link: magnet, Name: "Test Anime - 01"}
	db := newTestDB(t, tr)

	dl := download.NewDownloadClient()
	if err := dl.Init(&conf.DownloaderConfig{Type: "mock", SavePath: "/downloads/Bangumi"}); err != nil {
		t.Fatalf("dl.Init error: %v", err)
	}

	handler := NewAddHandler(db, dl)
	task := taskrunner.NewAddTask(tr, &model.Bangumi{OfficialTitle: "Test Anime", Season: 1})

	res := handler(context.Background(), task)
	if res.Err != nil || res.PollAfter != 0 {
		t.Fatalf("AddHandler result = %+v, want zero PhaseResult", res)
	}
	if task.Torrent.DownloadUID != v1Hash {
		t.Fatalf("task.Torrent.DownloadUID = %q, want %q", task.Torrent.DownloadUID, v1Hash)
	}
	if task.Torrent.Downloaded != model.DownloadSending {
		t.Fatalf("task.Torrent.Downloaded = %d, want DownloadSending", task.Torrent.Downloaded)
	}

	got := loadTorrent(t, db, magnet)
	if got.DownloadUID != v1Hash || got.Downloaded != model.DownloadSending {
		t.Fatalf("db torrent = %+v, want DUID=%s DownloadSending", got, v1Hash)
	}
}

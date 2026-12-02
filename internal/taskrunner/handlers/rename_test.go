package handlers

import (
	"context"
	"errors"
	"testing"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/rename"
	"goto-bangumi/internal/taskrunner"
)

type stubRenameDownloader struct {
	download.BaseDownloader
	files     []download.TorrentFile
	filesErr  error
	renameErr error
}

func (d *stubRenameDownloader) ListFiles(context.Context, download.TorrentRef) ([]download.TorrentFile, error) {
	if d.filesErr != nil {
		return nil, d.filesErr
	}
	return d.files, nil
}

func (d *stubRenameDownloader) RenameFiles(context.Context, download.TorrentRef, []download.RenamePlan) error {
	return d.renameErr
}

func TestRenameHandler_RetriesTransientErrorUpToLimitWithoutMarkingRenamed(t *testing.T) {
	torrent := &model.Torrent{
		Link:        "torrent-net-rename",
		Name:        "[ANi] 败犬女主太多了！ - 02 [1080p].mp4",
		DownloadUID: "hash-net",
	}
	db := newTestDB(t, torrent)

	dl := download.NewDownloadClient()
	dl.Downloader = &stubRenameDownloader{
		files:     []download.TorrentFile{{Key: "[ANi] 败犬女主太多了！ - 02 [1080p].mp4", Name: "[ANi] 败犬女主太多了！ - 02 [1080p].mp4"}},
		renameErr: apperrors.Mark(errors.New("rpc timeout"), apperrors.ErrTransient),
	}
	handler := NewRenameHandler(db, rename.New(db, dl))
	task := taskrunner.NewRenameTask(torrent, &model.Bangumi{OfficialTitle: "败犬女主太多了", Season: 1})

	for attempt := 1; attempt <= renameRetry.Max; attempt++ {
		res := handler(context.Background(), task)
		if res.Err != nil {
			t.Fatalf("attempt %d: unexpected terminal error: %v", attempt, res.Err)
		}
		if res.PollAfter != renameRetry.Delay {
			t.Fatalf("attempt %d: PollAfter = %v, want %v", attempt, res.PollAfter, renameRetry.Delay)
		}
		if got := loadTorrent(t, db, torrent.Link); got.Renamed {
			t.Fatalf("attempt %d: torrent should not be marked renamed on transient error", attempt)
		}
	}

	// 超过重试上限后返回 Err 终止任务，且不标为已重命名
	res := handler(context.Background(), task)
	if res.Err == nil {
		t.Fatal("expected terminal error after exceeding renameRetry.Max")
	}
	if got := loadTorrent(t, db, torrent.Link); got.Renamed {
		t.Fatal("torrent should not be marked renamed after terminal failure")
	}
}

func TestRenameHandler_NonRetryableAndParseErrorsFailImmediatelyWithoutMarkingRenamed(t *testing.T) {
	cases := []struct {
		name string
		dl   *stubRenameDownloader
	}{
		{
			name: "missing files error",
			dl: &stubRenameDownloader{
				filesErr: errors.New("[CloudDrive2] downloaded entry not found"),
			},
		},
		{
			name: "empty file list",
			dl: &stubRenameDownloader{
				files: nil,
			},
		},
		{
			name: "unparseable episode does not retry",
			dl: &stubRenameDownloader{
				files: []download.TorrentFile{{Key: "readme.txt", Name: "readme.txt"}},
			},
		},
		{
			name: "downloader rename non-retryable error",
			dl: &stubRenameDownloader{
				files:     []download.TorrentFile{{Key: "[ANi] 败犬女主太多了！ - 02 [1080p].mp4", Name: "[ANi] 败犬女主太多了！ - 02 [1080p].mp4"}},
				renameErr: errors.New("permission denied"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			torrent := &model.Torrent{
				Link:        "link-" + tc.name,
				Name:        "test-torrent",
				DownloadUID: "hash-fail",
			}
			db := newTestDB(t, torrent)
			dl := download.NewDownloadClient()
			dl.Downloader = tc.dl

			handler := NewRenameHandler(db, rename.New(db, dl))
			task := taskrunner.NewRenameTask(torrent, &model.Bangumi{OfficialTitle: "败犬女主太多了", Season: 1})

			res := handler(context.Background(), task)
			if res.Err == nil {
				t.Fatalf("expected non-nil error, got result=%+v", res)
			}
			if res.PollAfter != 0 {
				t.Fatalf("PollAfter = %v, want 0 (should not retry)", res.PollAfter)
			}
			if got := loadTorrent(t, db, torrent.Link); got.Renamed {
				t.Fatal("torrent should not be marked renamed on error")
			}
		})
	}
}

func TestRenameHandler_SuccessMarksRenamed(t *testing.T) {
	torrent := &model.Torrent{
		Link:        "torrent-ok-rename",
		Name:        "[ANi] 败犬女主太多了！ - 02 [1080p].mp4",
		DownloadUID: "hash-ok",
	}
	db := newTestDB(t, torrent)

	dl := download.NewDownloadClient()
	dl.Downloader = &stubRenameDownloader{
		files: []download.TorrentFile{{Key: "[ANi] 败犬女主太多了！ - 02 [1080p].mp4", Name: "[ANi] 败犬女主太多了！ - 02 [1080p].mp4"}},
	}
	handler := NewRenameHandler(db, rename.New(db, dl))
	task := taskrunner.NewRenameTask(torrent, &model.Bangumi{OfficialTitle: "败犬女主太多了", Season: 1})

	res := handler(context.Background(), task)
	if res.Err != nil || res.PollAfter != 0 {
		t.Fatalf("unexpected result = %+v, want empty PhaseResult", res)
	}
	if got := loadTorrent(t, db, torrent.Link); !got.Renamed {
		t.Fatal("torrent should be marked renamed after successful rename")
	}
}

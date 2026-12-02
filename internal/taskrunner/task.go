package taskrunner

import (
	"time"

	"goto-bangumi/internal/model"
)

// Phase 任务阶段
type Phase int

const (
	PhaseAdding      Phase = iota // 添加到下载器
	PhaseDownloading              // 批量检查入列并等待下载完成
	PhaseRenaming                 // 重命名文件
	PhaseCompleted                // 完成
	PhaseFailed                   // 失败
	PhaseEnd                      // 任务完成标志
)

func (p Phase) String() string {
	switch p {
	case PhaseAdding:
		return "adding"
	case PhaseDownloading:
		return "downloading"
	case PhaseRenaming:
		return "renaming"
	case PhaseCompleted:
		return "completed"
	case PhaseFailed:
		return "failed"
	case PhaseEnd:
		return "end"
	default:
		return "unknown"
	}
}

// IsTerminal 是否为终态
func (p Phase) IsTerminal() bool {
	return p == PhaseEnd
}

// Task 下载任务。
// 任务由所属协程串行推进（进入批量阶段时交由对应 batcher 单协程独占读写），无需额外锁保护。
type Task struct {
	CurrentPhase Phase

	RetryCount   int // 当前阶段连续可重试错误（apperrors.IsRetryable）的次数，由 handler 维护，阶段推进时重置
	MissingCount int // 下载阶段种子连续未出现在下载器列表中的次数（业务状态，非错误），阶段推进时重置

	// 业务数据
	StartTime time.Time // 进入执行的时间（用于下载超时判断）
	ErrorMsg  string    // 不可重试失败时的错误信息

	// 关联对象（内存引用）
	Torrent *model.Torrent
	Bangumi *model.Bangumi
}

// NewAddTask 创建下载任务（从 PhaseAdding 开始）
func NewAddTask(torrent *model.Torrent, bangumi *model.Bangumi) *Task {
	return &Task{
		CurrentPhase: PhaseAdding,
		Torrent:      torrent,
		Bangumi:      bangumi,
	}
}

// NewRenameTask 创建重命名任务（从 PhaseRenaming 开始）
func NewRenameTask(torrent *model.Torrent, bangumi *model.Bangumi) *Task {
	return &Task{
		CurrentPhase: PhaseRenaming,
		Torrent:      torrent,
		Bangumi:      bangumi,
	}
}

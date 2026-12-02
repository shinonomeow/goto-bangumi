package model

import (
	"context"
	"time"
)

// TaskPhase 任务阶段
type TaskPhase int

const (
	PhaseAdding      TaskPhase = iota // 添加到下载器
	PhaseDownloading                  // 批量检查入列并等待下载完成
	PhaseRenaming                     // 重命名文件
	PhaseCompleted                    // 完成
	PhaseFailed                       // 失败
	PhaseEnd                          // 任务完成标志
)

func (p TaskPhase) String() string {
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
func (p TaskPhase) IsTerminal() bool {
	return p == PhaseEnd
}

// Task 下载任务。
// 任务由所属协程串行推进（进入批量阶段时交由对应 batcher 单协程独占读写），无需额外锁保护。
type Task struct {
	CurrentPhase TaskPhase

	RetryCount int             // 当前阶段的可重试错误次数，由 handler 维护，阶段推进时重置
	Ctx        context.Context // 任务上下文（只读，供批量 handler 检查单任务是否取消）

	// 业务数据
	StartTime time.Time // 进入执行的时间（用于下载超时判断）
	ErrorMsg  string    // 不可重试失败时的错误信息

	// 关联对象（内存引用）
	Torrent *Torrent
	Bangumi *Bangumi
}

// NewAddTask 创建下载任务（从 PhaseAdding 开始）
func NewAddTask(torrent *Torrent, bangumi *Bangumi) *Task {
	return &Task{
		CurrentPhase: PhaseAdding,
		Torrent:      torrent,
		Bangumi:      bangumi,
	}
}

// NewRenameTask 创建重命名任务（从 PhaseRenaming 开始）
func NewRenameTask(torrent *Torrent, bangumi *Bangumi) *Task {
	return &Task{
		CurrentPhase: PhaseRenaming,
		Torrent:      torrent,
		Bangumi:      bangumi,
	}
}

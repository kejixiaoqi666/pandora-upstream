// Package access 记录节点上各账号的访问日志并去重整理，用于追根溯源（docs/pdnd-access-log.md）。
//
// 铁律（用户 11-04）：
//  1. 不影响转发：转发路径上只在连接建立时做一次非阻塞入队（Recorder.Record），不加锁处理 map、不写盘、不等待；
//     聚合、落盘都在独立 goroutine 里，任何故障只会让「记录降级」，转发照常。
//  2. 不省略：节点不合并目标、不按上限丢桶、不做判断；内存到阈值就提前封存落盘（同一个键可出现在几个窗口里，
//     去重合并交给面板）。仅有的丢失情形（队列瞬时满、磁盘写不下）都显式写成「缺口」记录，不静默。
//  3. 节点只记事实，判断与报告在面板。
//
// 每个窗口一个 gzip 成员追加进当天的文件，按面板分目录，封存的日文件带 SHA-256 摘要。Recorder 为 nil 即关闭。
package access

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// 缺省值与硬上限。
const (
	DefaultWindow        = 5 * time.Minute
	DefaultRetentionDays = 30
	DefaultMaxBytes      = int64(2) << 30
	DefaultSealBuckets   = 10000
	// MaxSealBuckets 是封存阈值的上限：一个窗口的桶数不超过它，一份上报才装得下整个窗口（窗口不拆）。
	MaxSealBuckets    = 10000
	DefaultQueueSize  = 65536
	DefaultMaxPending = 200000
	minWindow         = time.Minute
	maxWindow         = time.Hour
)

// Config 是本机配置（与 config.json 同目录的 access.json）。缺省关闭：文件不存在或 enabled 为 false 时节点不留证。
type Config struct {
	Enabled bool `json:"enabled"`
	// Dir 是留证目录；空则用状态目录下的 access/。
	Dir string `json:"dir"`
	// WindowSeconds 是一个桶的时间窗，60–3600，缺省 300。
	WindowSeconds int `json:"window_seconds"`
	// RetentionDays 是保留天数，缺省 30。
	RetentionDays int `json:"retention_days"`
	// MaxBytes 是留证目录总量上限（字节），缺省 2 GiB；超限先删最旧的天。
	MaxBytes int64 `json:"max_bytes"`
	// SealBuckets 是内存里桶数的封存阈值，缺省与上限都是 10000（上报按整个窗口装，窗口不拆）：到了就提前封存当前窗口落盘，不丢也不合并（同一个键可以出现在相邻的几个窗口里，由面板合并）。
	SealBuckets int `json:"seal_buckets"`
	// QueueSize 是转发路径到聚合协程的队列长度，缺省 65536；队列瞬时满时转发路径绝不等待，这一条记入缺口并上报。
	QueueSize int `json:"queue_size"`
	// MaxPendingBuckets 是写盘失败（目录满、磁盘错误）时内存里最多暂存的桶数，缺省 200000；超过后最旧的暂存窗口改记缺口。
	MaxPendingBuckets int `json:"max_pending_buckets"`
}

// LoadConfig 读 path 处的配置。文件不存在返回关闭的缺省配置；文件坏了返回错误（调用方记日志并保持关闭）。
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, fmt.Errorf("access.json: %w", err)
	}
	return c.normalized()
}

func (c Config) normalized() (Config, error) {
	if c.WindowSeconds == 0 {
		c.WindowSeconds = int(DefaultWindow / time.Second)
	}
	if w := time.Duration(c.WindowSeconds) * time.Second; w < minWindow || w > maxWindow {
		return Config{}, fmt.Errorf("access.json: window_seconds %d out of range [60, 3600]", c.WindowSeconds)
	}
	if c.RetentionDays == 0 {
		c.RetentionDays = DefaultRetentionDays
	}
	if c.RetentionDays < 1 || c.RetentionDays > 365 {
		return Config{}, fmt.Errorf("access.json: retention_days %d out of range [1, 365]", c.RetentionDays)
	}
	if c.MaxBytes == 0 {
		c.MaxBytes = DefaultMaxBytes
	}
	if c.MaxBytes < 1<<20 {
		return Config{}, fmt.Errorf("access.json: max_bytes %d below 1 MiB", c.MaxBytes)
	}
	if c.SealBuckets == 0 {
		c.SealBuckets = DefaultSealBuckets
	}
	if c.SealBuckets < 1 || c.SealBuckets > MaxSealBuckets {
		return Config{}, fmt.Errorf("access.json: seal_buckets %d out of range [1, %d]", c.SealBuckets, MaxSealBuckets)
	}
	if c.QueueSize == 0 {
		c.QueueSize = DefaultQueueSize
	}
	if c.QueueSize < 1 {
		return Config{}, fmt.Errorf("access.json: queue_size %d must be positive", c.QueueSize)
	}
	if c.MaxPendingBuckets == 0 {
		c.MaxPendingBuckets = DefaultMaxPending
	}
	if c.MaxPendingBuckets < 1 {
		return Config{}, fmt.Errorf("access.json: max_pending_buckets %d must be positive", c.MaxPendingBuckets)
	}
	return c, nil
}

func (c Config) window() time.Duration { return time.Duration(c.WindowSeconds) * time.Second }

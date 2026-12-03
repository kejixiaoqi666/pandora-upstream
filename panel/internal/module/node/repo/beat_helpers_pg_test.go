package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// updateNodeRuntimes 记只带节点运行状态的一拍（没有实例、没有指标），返回 nodes 上真的变了的节点 id。
func updateNodeRuntimes(ctx context.Context, r *Repo, serverID uuid.UUID, rows []NodeRuntimeRow, at time.Time) ([]uuid.UUID, error) {
	res, err := r.RecordBeat(ctx, BeatWrite{ServerID: serverID, At: at, InstanceStaleBefore: at, Rows: rows})
	return res.Changed, err
}

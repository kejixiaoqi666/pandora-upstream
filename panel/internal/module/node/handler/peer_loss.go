package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// 服务器按对端网段的重传概览，形状照前端 panel/frontend/src/admin/screens/servers/ 的 peerLossSchema。

type peerLossPeerDTO struct {
	Prefix                 string  `json:"prefix"`
	Conns                  int     `json:"conns"`
	SegsOut                int64   `json:"segs_out"`
	SegsRetrans            int64   `json:"segs_retrans"`
	BytesSent              int64   `json:"bytes_sent"`
	BytesRetrans           int64   `json:"bytes_retrans"`
	RetransPermille        float64 `json:"retrans_permille"`
	ShareOfRetransPermille float64 `json:"share_of_retrans_permille"`
}

type peerLossResponse struct {
	WindowHours          int               `json:"window_hours"`
	TotalSegsOut         int64             `json:"total_segs_out"`
	TotalSegsRetrans     int64             `json:"total_segs_retrans"`
	TotalRetransPermille float64           `json:"total_retrans_permille"`
	Peers                []peerLossPeerDTO `json:"peers"`
	// RestRetransPermille 是去掉前几名网段后其余部分的重传率；其余没有发送量时为 null。
	RestRetransPermille *float64 `json:"rest_retrans_permille"`
}

func peerLossResponseFrom(r service.PeerLossReport) peerLossResponse {
	out := peerLossResponse{
		WindowHours: r.WindowHours, TotalSegsOut: r.TotalSegsOut, TotalSegsRetrans: r.TotalSegsRetrans,
		TotalRetransPermille: r.TotalRetransPermille, RestRetransPermille: r.RestRetransPermille,
		Peers: make([]peerLossPeerDTO, 0, len(r.Peers)),
	}
	for _, p := range r.Peers {
		out.Peers = append(out.Peers, peerLossPeerDTO{
			Prefix: p.Prefix, Conns: p.Conns, SegsOut: p.SegsOut, SegsRetrans: p.SegsRetrans,
			BytesSent: p.BytesSent, BytesRetrans: p.BytesRetrans,
			RetransPermille: p.RetransPermille, ShareOfRetransPermille: p.ShareOfRetransPermille,
		})
	}
	return out
}

// serverPeerLoss 返回服务器最近 hours 小时（1..48，缺省 1）按对端网段的重传概览（GET /v1/servers/:id/peer-loss?hours=）。
func (h *Handler) serverPeerLoss(c *gin.Context) {
	id, err := poolPathID(c, "id")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	hours, err := strconv.Atoi(c.Query("hours"))
	if err != nil {
		hours = 1
	}
	r, err := h.svc.ServerPeerLoss(c.Request.Context(), id, hours)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, peerLossResponseFrom(r))
}

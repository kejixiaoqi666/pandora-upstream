package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

var ErrShopClaim = errors.New("reseller: 域名已被绑定")

type Shop struct {
	Owner, Challenge uuid.UUID
	Host, Status     string
	CheckedAt        time.Time
	ValidUntil       *time.Time
}

func (r *Repo) Shop(ctx context.Context, owner uuid.UUID) (Shop, error) {
	var row Shop
	err := r.d.Conn(ctx).Raw(`SELECT * FROM reseller_shop_domains WHERE owner=?`, owner).Scan(&row).Error
	return row, err
}

func (r *Repo) LiveShop(ctx context.Context, owner uuid.UUID, host string) (Shop, error) {
	var row Shop
	q := r.d.Conn(ctx).Table("reseller_shop_domains AS d").Select("d.*").Joins("JOIN resellers r ON r.user_id=d.owner").Where("r.status='active' AND d.status='active' AND d.valid_until > now()")
	if host != "" {
		q = q.Where("d.host=?", host)
	} else {
		q = q.Where("d.owner=?", owner)
	}
	err := q.Scan(&row).Error
	return row, err
}

// 验证通过到实际结算之间可能解绑又重绑，按这次绑定的挑战值锁到事务结束。
func (r *Repo) LockShopBinding(ctx context.Context, owner, challenge uuid.UUID, host string) (bool, error) {
	var ok bool
	err := r.d.Conn(ctx).Raw(`SELECT true FROM reseller_shop_domains d JOIN resellers r ON d.owner=r.user_id
 WHERE d.owner=? AND d.host=? AND d.challenge=? AND d.status='active' AND r.status='active'
 AND d.valid_until>clock_timestamp() FOR SHARE OF d`, owner, host, challenge).Scan(&ok).Error
	return ok, err
}

// 调用方锁住分销商行。同一域名重发保留挑战和证书状态。
func (r *Repo) SetShop(ctx context.Context, owner uuid.UUID, host string) (bool, error) {
	q := r.d.Conn(ctx)
	if host == "" {
		res := q.Exec(`DELETE FROM reseller_shop_domains WHERE owner=?`, owner)
		return res.RowsAffected > 0, res.Error
	}
	res := q.Exec(`INSERT INTO reseller_shop_domains(owner,host) VALUES (?,?) ON CONFLICT(owner) DO UPDATE
 SET host=excluded.host, challenge=excluded.challenge, status='pending',checked_at=now(),valid_until=NULL
 WHERE reseller_shop_domains.host<>excluded.host`, owner, host)
	return res.RowsAffected > 0, mapErr(res.Error)
}

// DNS 与 TLS 检查在事务外。换绑、解绑或有更新的检查结果后，旧检查不得写回。
func (r *Repo) CheckedShop(ctx context.Context, old Shop, status string, until *time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE reseller_shop_domains SET status=?,valid_until=?,checked_at=clock_timestamp()
 WHERE owner=? AND challenge=? AND status=? AND checked_at=?`, status, until, old.Owner, old.Challenge, old.Status, old.CheckedAt)
	return res.RowsAffected > 0, mapErr(res.Error)
}

func (r *Repo) DueShops(ctx context.Context) ([]Shop, error) {
	var rows []Shop
	err := r.d.Conn(ctx).Raw(`SELECT * FROM reseller_shop_domains WHERE status IN ('issuing','active')
 ORDER BY checked_at,owner LIMIT 250`).Scan(&rows).Error
	return rows, err
}

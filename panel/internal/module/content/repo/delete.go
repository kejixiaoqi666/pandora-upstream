package repo

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/content/model"
)

// LockSlug 按版本号升序锁住一篇内容（同一个 slug）的全部版本并返回；没有任何版本回空切片。
// 发新版本的 LatestVersionForUpdate 锁的是最新那行，删除把它一并锁住，两者互斥。
func (r *Repo) LockSlug(ctx context.Context, slug string) ([]model.Page, error) {
	var rows []model.Page
	err := r.d.Conn(ctx).Raw(`SELECT * FROM content_pages WHERE slug = ? ORDER BY version FOR UPDATE`, slug).Scan(&rows).Error
	return rows, mapErr(err)
}

// DeleteSlug 物理删除一篇内容的全部版本，返回删掉的行数。没有表引用内容页。
func (r *Repo) DeleteSlug(ctx context.Context, slug string) (int64, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM content_pages WHERE slug = ?`, slug)
	return res.RowsAffected, mapErr(res.Error)
}
